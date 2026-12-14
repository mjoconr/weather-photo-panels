// Package whatsapp links the owner's own WhatsApp account as a companion device and
// harvests photos from explicitly enabled groups.
//
// The listener is strictly read-only:
//   - it never sends messages and never calls MarkRead;
//   - it never calls SendPresence, so whatsmeow keeps sending "inactive" delivery
//     receipts and galah does not make the account appear online;
//   - DMs, status updates, view-once media, and every group not enabled in
//     watched_groups are ignored before any media is downloaded.
//
// The only outbound traffic besides the encrypted socket is media download from
// WhatsApp's CDN and, if the admin clicks "Unlink", a Logout. History sync (see
// backfill.go) is received, never requested: galah does not ask the phone for older
// messages or for re-uploads of expired media.
package whatsapp

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mjoconr/galah/internal/photos"
	"github.com/mjoconr/galah/internal/store"
	qrcode "github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// Connection states reported by Status.
const (
	StateUnpaired     = "unpaired"
	StatePairing      = "pairing"
	StateConnecting   = "connecting"
	StateConnected    = "connected"
	StateDisconnected = "disconnected"
)

// Outcomes of handling one message (useful for logs and tests).
const (
	OutIngested  = "ingested"
	OutDuplicate = "duplicate"
	OutNotGroup  = "ignored: not a group"
	OutUnwatched = "ignored: group not enabled"
	OutNoImage   = "ignored: not an image"
	OutForwarded = "ignored: forwarded"
	OutViewOnce  = "ignored: view-once"
	OutTooBig    = "ignored: too large"
)

const maxMediaBytes = 40 << 20

// Status is a snapshot of the WhatsApp link for the admin UI.
type Status struct {
	State     string
	Paired    bool
	Connected bool
	JID       string
	PushName  string
	LastError string
}

// Group is a joined WhatsApp group.
type Group struct {
	JID  string
	Name string
}

// Ingester is the part of photos.Ingestor the listener needs.
type Ingester interface {
	Ingest(ctx context.Context, data []byte, m photos.Meta) (*store.Photo, error)
}

// fileKnowner is implemented by photos.Ingestor: it lets a message whose WhatsApp file hash
// we already hold be recorded as an extra source without downloading it again.
type fileKnowner interface {
	KnownFile(ctx context.Context, m photos.Meta) bool
}

type downloader interface {
	Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error)
}

// Logf is used for human-readable log lines.
type Logf func(format string, args ...any)

// Service owns the whatsmeow client.
type Service struct {
	st        *store.Store
	ing       Ingester
	wlog      waLog.Logger
	logf      Logf
	container *sqlstore.Container
	rootCtx   context.Context
	stopLoop  context.CancelFunc

	mu         sync.Mutex
	client     *whatsmeow.Client
	qr         []byte
	pairing    bool
	connecting bool
	connected  bool
	lastErr    string
	sem        chan struct{}

	bfRun sync.Mutex    // serialises backfill runs
	pace  time.Duration // pause between backfill downloads

	// overridable for tests
	dl            downloader // nil = the connected whatsmeow client
	resolveSender func(ctx context.Context, info types.MessageInfo) string
	resolveGroup  func(ctx context.Context, jid types.JID) string
	account       func() string // linked account JID; nil = from the connected client

	videoDir  string // where archived videos live; "" disables the video archive
	vidRun    sync.Mutex
	vidAgain  atomic.Bool
	freeBytes func(dir string) uint64 // free disk space; nil = ask the OS (tests override)
}

// Options configure New.
type Options struct {
	DBPath   string // whatsmeow session store, e.g. /var/lib/galah/whatsapp.db
	LogLevel string // whatsmeow log level (DEBUG/INFO/WARN/ERROR); "" = WARN
	VideoDir string // directory for archived videos, e.g. /var/lib/galah/videos; "" = do not archive videos
	Logf     Logf
}

// New opens the session store. rootCtx bounds background work. Call Start to
// reconnect an already-paired device.
func New(rootCtx context.Context, opt Options, st *store.Store, ing Ingester) (*Service, error) {
	if opt.LogLevel == "" {
		opt.LogLevel = "WARN"
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	wl := waLog.Stdout("whatsmeow", opt.LogLevel, false)
	// modernc.org/sqlite registers the driver as "sqlite"; whatsmeow accepts any "sqlite*" dialect.
	c, err := sqlstore.New(rootCtx, "sqlite", store.DSN(opt.DBPath), wl)
	if err != nil {
		return nil, fmt.Errorf("whatsapp session store: %w", err)
	}
	requestFullHistory() // before any pairing: the props go into the registration payload
	s := &Service{st: st, ing: ing, wlog: wl, logf: opt.Logf, container: c, rootCtx: rootCtx, sem: make(chan struct{}, 2), pace: defaultPace}
	s.resolveSender = s.defaultSender
	s.resolveGroup = s.defaultGroup
	s.videoDir = opt.VideoDir
	loopCtx, stop := context.WithCancel(rootCtx)
	s.stopLoop = stop
	go s.backfillLoop(loopCtx)
	return s, nil
}

// Start reconnects if a device is already paired; otherwise it does nothing.
func (s *Service) Start(ctx context.Context) error {
	dev, err := s.container.GetFirstDevice(ctx)
	if err != nil {
		return err
	}
	if dev.ID == nil {
		return nil
	}
	// connect as the newest stored pairing, not whatsmeow's "first" (oldest) row
	if devs, err := s.devicesNewestFirst(ctx, types.EmptyJID); err == nil && len(devs) > 0 {
		s.logf("whatsapp: %d stored device(s) %v: connecting as the newest, %s", len(devs), deviceIDs(devs), devs[0].ID)
		dev = devs[0]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.client = s.buildClient(dev)
	return s.connectLocked()
}

// Close drops the socket (without unlinking the device) and closes the session store.
func (s *Service) Close() error {
	if s.stopLoop != nil {
		s.stopLoop()
	}
	s.mu.Lock()
	if s.client != nil {
		s.client.Disconnect()
	}
	s.mu.Unlock()
	return s.container.Close()
}

func (s *Service) buildClient(dev *wastore.Device) *whatsmeow.Client {
	c := whatsmeow.NewClient(dev, s.wlog)
	var id types.JID // whatsmeow clears Store.ID when it drops a removed device, so remember it
	if dev.ID != nil {
		id = *dev.ID
	}
	c.AddEventHandler(func(evt any) {
		s.handleEvent(c, evt)
		if lo, ok := evt.(*events.LoggedOut); ok {
			go s.onLoggedOut(c, id, lo)
		}
	})
	return c
}

func (s *Service) connectLocked() error {
	s.connecting = true
	s.lastErr = ""
	if err := s.client.Connect(); err != nil {
		s.connecting = false
		s.lastErr = err.Error()
		return err
	}
	return nil
}

func (s *Service) handleEvent(c *whatsmeow.Client, evt any) {
	switch e := evt.(type) {
	case *events.Connected:
		s.mu.Lock()
		s.connected, s.connecting, s.pairing, s.qr, s.lastErr = true, false, false, nil, ""
		s.mu.Unlock()
		s.logf("whatsapp: connected")
		go s.RunBackfill(s.rootContext()) // groups already ticked: pick up pending history
	case *events.Disconnected:
		s.mu.Lock()
		s.connected = false
		s.mu.Unlock()
		s.logf("whatsapp: disconnected")
	case *events.PairSuccess:
		s.mu.Lock()
		s.pairing, s.qr = false, nil
		s.mu.Unlock()
		s.logf("whatsapp: paired as %s", e.ID)
	case *events.LoggedOut:
		s.mu.Lock()
		s.connected, s.connecting, s.pairing, s.qr = false, false, false, nil
		s.lastErr = "logged out from the phone (relink needed)"
		s.mu.Unlock()
		s.logf("whatsapp: logged out (reason %v)", e.Reason)
	case *events.ConnectFailure:
		s.mu.Lock()
		s.lastErr = fmt.Sprintf("connect failure: %v", e.Reason)
		s.mu.Unlock()
	case *events.Message:
		go s.process(c, e)
	case *events.HistorySync:
		go s.handleHistory(c, e)
	}
}

func (s *Service) process(c *whatsmeow.Client, e *events.Message) {
	// Cheap pre-filter so we never even queue work for DMs or unwatched groups.
	if !e.Info.IsGroup || !s.st.GroupEnabled(s.rootCtx, e.Info.Chat.String()) {
		return
	}
	s.sem <- struct{}{}
	defer func() { <-s.sem }()
	ctx, cancel := context.WithTimeout(s.rootCtx, 2*time.Minute)
	defer cancel()
	out, err := s.handleMessage(ctx, c, e)
	switch {
	case err != nil:
		s.logf("whatsapp: message %s: %v", e.Info.ID, err)
	case out == OutIngested:
		s.logf("whatsapp: ingested photo from %s in %s", e.Info.PushName, e.Info.Chat)
	}
}

// handleMessage decides whether a message is an image worth keeping and ingests it.
func (s *Service) handleMessage(ctx context.Context, dl downloader, e *events.Message) (string, error) {
	if !e.Info.IsGroup {
		return OutNotGroup, nil
	}
	chat := e.Info.Chat.String()
	if !s.st.GroupEnabled(ctx, chat) {
		return OutUnwatched, nil
	}
	live := unwrapAssociated(e) // the motion part of a live photo arrives wrapped
	if e.Message.GetVideoMessage() != nil {
		v, why := s.filterVideo(ctx, e)
		if v == nil {
			s.recordFiltered(ctx, e, why, "live", live)
			return why, nil
		}
		return s.captureVideo(ctx, e, v, live)
	}
	img, why := s.filterImage(ctx, e)
	if img == nil {
		s.recordFiltered(ctx, e, why, "live", live)
		return why, nil
	}
	if s.st.HasMessage(ctx, chat, e.Info.ID) {
		_ = s.st.MarkSkippedRecovered(ctx, chat, e.Info.ID)
		return OutDuplicate, nil
	}
	meta := photos.Meta{
		MsgID:      e.Info.ID,
		Source:     "whatsapp",
		Sender:     s.resolveSender(ctx, e.Info),
		SenderJID:  senderJID(e.Info.Sender),
		Caption:    img.GetCaption(),
		GroupJID:   chat,
		GroupName:  s.resolveGroup(ctx, e.Info.Chat),
		ChatType:   store.ChatGroup,
		AccountJID: s.accountJID(),
		FileSHA256: fileSHAHex(img),
		TakenAt:    e.Info.Timestamp,
	}
	if s.knownFile(ctx, meta) {
		_ = s.st.MarkSkippedDuplicate(ctx, chat, e.Info.ID)
		return OutDuplicate, nil
	}
	data, err := dl.Download(ctx, img)
	if err != nil {
		err = fmt.Errorf("download: %w", err)
		s.recordSkip(ctx, e, store.MediaImage, skipReasonForError(err), "live", marshalOrNil(slimImage(img)), 1, err.Error())
		return "", err
	}
	if _, err := s.ing.Ingest(ctx, data, meta); err != nil {
		if errors.Is(err, store.ErrDuplicate) {
			_ = s.st.MarkSkippedDuplicate(ctx, chat, e.Info.ID)
			return OutDuplicate, nil
		}
		err = fmt.Errorf("ingest: %w", err)
		s.recordSkip(ctx, e, store.MediaImage, store.SkipIngest, "live", marshalOrNil(slimImage(img)), 1, err.Error())
		return "", err
	}
	_ = s.st.MarkSkippedRecovered(ctx, chat, e.Info.ID)
	return OutIngested, nil
}

// accountJID is the linked WhatsApp account that received a message ("" when unknown).
func (s *Service) accountJID() string {
	if s.account != nil {
		return s.account()
	}
	if c := s.currentClient(); c != nil && c.Store != nil && c.Store.ID != nil {
		return c.Store.ID.ToNonAD().String()
	}
	return ""
}

// senderJID is a stable, device-less form of a sender's JID ("" when empty).
func senderJID(j types.JID) string {
	if j.IsEmpty() {
		return ""
	}
	return j.ToNonAD().String()
}

func fileSHAHex(img *waE2E.ImageMessage) string {
	if h := img.GetFileSHA256(); len(h) > 0 {
		return hex.EncodeToString(h)
	}
	return ""
}

// knownFile records the message as another source of a photo we already hold (same
// WhatsApp file hash) and reports whether it did, so the download can be skipped.
func (s *Service) knownFile(ctx context.Context, m photos.Meta) bool {
	k, ok := s.ing.(fileKnowner)
	return ok && k.KnownFile(ctx, m)
}

func (s *Service) currentClient() *whatsmeow.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

func (s *Service) defaultSender(ctx context.Context, info types.MessageInfo) string {
	c := s.currentClient()
	if info.IsFromMe && c != nil && c.Store != nil && c.Store.PushName != "" {
		return c.Store.PushName
	}
	if n := strings.TrimSpace(info.PushName); n != "" {
		return n
	}
	if c != nil && c.Store != nil && c.Store.Contacts != nil {
		for _, j := range []types.JID{info.Sender, info.SenderAlt} {
			if j.IsEmpty() {
				continue
			}
			if ci, err := c.Store.Contacts.GetContact(ctx, j); err == nil && ci.Found {
				for _, n := range []string{ci.FullName, ci.FirstName, ci.PushName, ci.BusinessName} {
					if strings.TrimSpace(n) != "" {
						return strings.TrimSpace(n)
					}
				}
			}
		}
	}
	return "Family"
}

func (s *Service) defaultGroup(ctx context.Context, jid types.JID) string {
	if g, ok, _ := s.st.Group(ctx, jid.String()); ok && g.Name != "" {
		return g.Name
	}
	if c := s.currentClient(); c != nil && c.IsConnected() {
		if gi, err := c.GetGroupInfo(ctx, jid); err == nil && gi.Name != "" {
			_ = s.st.SetGroupName(ctx, jid.String(), gi.Name)
			return gi.Name
		}
	}
	return ""
}

// ---- admin-facing API ----

// Status reports the current link state.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{LastError: s.lastErr}
	if s.client != nil && s.client.Store != nil {
		if id := s.client.Store.ID; id != nil {
			st.Paired = true
			st.JID = id.String()
		}
		st.PushName = s.client.Store.PushName
	}
	st.Connected = s.connected && s.client != nil && s.client.IsConnected()
	switch {
	case s.pairing:
		st.State = StatePairing
	case !st.Paired:
		st.State = StateUnpaired
	case st.Connected:
		st.State = StateConnected
	case s.connecting:
		st.State = StateConnecting
	default:
		st.State = StateDisconnected
	}
	return st
}

// CurrentQRPNG returns the PNG of the current pairing QR code, if pairing is in progress.
func (s *Service) CurrentQRPNG() ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.qr) == 0 {
		return nil, false
	}
	return append([]byte(nil), s.qr...), true
}

// StartPairing begins linking a new companion device. Poll CurrentQRPNG for the code.
func (s *Service) StartPairing(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil && s.client.Store != nil && s.client.Store.ID != nil {
		return errors.New("already linked; unlink first to pair a different account")
	}
	if s.client != nil { // abandon an earlier unfinished pairing attempt
		s.client.Disconnect()
	}
	c := s.buildClient(s.container.NewDevice())
	ch, err := c.GetQRChannel(s.rootCtx)
	if err != nil {
		return err
	}
	s.client = c
	s.pairing = true
	s.qr = nil
	s.lastErr = ""
	if err := c.Connect(); err != nil {
		s.pairing = false
		s.lastErr = err.Error()
		return err
	}
	go s.watchQR(c, ch)
	return nil
}

func (s *Service) watchQR(c *whatsmeow.Client, ch <-chan whatsmeow.QRChannelItem) {
	for item := range ch {
		s.mu.Lock()
		if s.client != c { // superseded
			s.mu.Unlock()
			continue
		}
		switch item.Event {
		case whatsmeow.QRChannelEventCode:
			if png, err := qrcode.Encode(item.Code, qrcode.Medium, 320); err == nil {
				s.qr, s.pairing = png, true
			}
		case "success":
			s.pairing, s.qr = false, nil
			s.connecting = true
		case "timeout":
			s.pairing, s.qr = false, nil
			s.lastErr = "pairing timed out - press Start pairing again"
			c.Disconnect()
		default:
			s.pairing, s.qr = false, nil
			if item.Error != nil {
				s.lastErr = "pairing failed: " + item.Error.Error()
			} else {
				s.lastErr = "pairing failed: " + item.Event
			}
		}
		s.mu.Unlock()
	}
}

// Disconnect unlinks galah from the WhatsApp account (Linked Devices -> removed) and
// wipes the local session. To merely stop listening, stop the service instead.
func (s *Service) Disconnect() error {
	s.mu.Lock()
	c := s.client
	s.mu.Unlock()
	if c == nil {
		return nil
	}
	var firstErr error
	if c.Store != nil && c.Store.ID != nil {
		ctx, cancel := context.WithTimeout(s.rootCtx, 15*time.Second)
		if err := c.Logout(ctx); err != nil {
			firstErr = err
			c.Disconnect()
			if derr := c.Store.Delete(ctx); derr != nil {
				firstErr = fmt.Errorf("%v; local delete: %w", err, derr)
			}
		}
		cancel()
	} else {
		c.Disconnect()
	}
	s.mu.Lock()
	s.client, s.connected, s.connecting, s.pairing, s.qr = nil, false, false, false, nil
	s.mu.Unlock()
	return firstErr
}

// ListJoinedGroups returns the groups the linked account is in, sorted by name.
func (s *Service) ListJoinedGroups(ctx context.Context) ([]Group, error) {
	c := s.currentClient()
	if c == nil || !c.IsConnected() {
		return nil, errors.New("whatsapp is not connected")
	}
	gs, err := c.GetJoinedGroups(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Group, 0, len(gs))
	for _, g := range gs {
		out = append(out, Group{JID: g.JID.String(), Name: g.Name})
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}
