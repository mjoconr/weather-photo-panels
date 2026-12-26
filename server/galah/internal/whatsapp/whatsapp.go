// Package whatsapp links one or more of the family's own WhatsApp accounts as companion
// devices and harvests photos from groups explicitly enabled per account.
//
// The listener is strictly read-only:
//   - it never sends messages and never calls MarkRead;
//   - it never calls SendPresence, so whatsmeow keeps sending "inactive" delivery
//     receipts and galah does not make the account appear online;
//   - DMs, status updates, view-once media, and every group not enabled in
//     watched_groups are ignored before any media is downloaded.
//
// The only outbound traffic besides the encrypted sockets is media download from
// WhatsApp's CDN, pairing a new device when the admin asks for it, and, if the admin
// clicks "Unlink" on an account, a Logout of that account's device. History sync (see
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

// Group is a joined WhatsApp group, as seen by one linked account.
type Group struct {
	Account string // account JID (user JID, no device part)
	JID     string
	Name    string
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

// Service owns one whatsmeow client per linked account.
type Service struct {
	st        *store.Store
	ing       Ingester
	wlog      waLog.Logger
	logf      Logf
	container *sqlstore.Container
	rootCtx   context.Context
	stopLoop  context.CancelFunc

	mu         sync.Mutex
	accts      map[string]*acct // running clients by account JID (user JID, no device part)
	pairClient *whatsmeow.Client
	qr         []byte
	pairing    bool
	pairErr    string
	sem        chan struct{}

	bfRun sync.Mutex    // serialises backfill runs
	pace  time.Duration // pause between backfill downloads

	// overridable for tests
	dl            downloader // nil = a connected whatsmeow client
	resolveSender func(ctx context.Context, info types.MessageInfo) string
	resolveGroup  func(ctx context.Context, jid types.JID) string
	account       func() string // linked account JID when the context carries none; nil = the primary client

	closed bool // set by Close: no reconnects after this

	bgMu     sync.Mutex
	bg       sync.WaitGroup  // background backfill/video runs started by the service
	bgStop   bool            // set by Close: no new background runs
	bgHooked bool            // store.BeforeClose hook registered
	rc       *reconnectHooks // nil = real timers, randomness and whatsmeow Connect (tests override)

	videoDir  string // where archived videos live; "" disables the video archive
	vidRun    sync.Mutex
	vidAgain  atomic.Bool
	freeBytes func(dir string) uint64 // free disk space; nil = ask the OS (tests override)
}

// acct is the running state of one linked account.
type acct struct {
	jid        string
	client     *whatsmeow.Client // nil once WhatsApp logged the device out
	connected  bool
	connecting bool
	lastErr    string

	// reconnect manager (reconnect.go)
	rcAttempt int     // reconnects scheduled since the link was last healthy
	rcTimer   rcTimer // pending reconnect
	upTimer   rcTimer // healthy-uptime timer, started on login
	rcSeq     uint64  // bumped whenever timers are cancelled, so a fired timer can tell it is stale
	rcPending bool    // a reconnect is scheduled or running
	halted    string  // why reconnecting stopped ("" = not stopped)
}

// Options configure New.
type Options struct {
	DBPath   string // whatsmeow session store, e.g. /var/lib/galah/whatsapp.db
	LogLevel string // whatsmeow log level (DEBUG/INFO/WARN/ERROR); "" = WARN
	VideoDir string // directory for archived videos, e.g. /var/lib/galah/videos; "" = do not archive videos
	Logf     Logf
}

// New opens the session store. rootCtx bounds background work. Call Start to
// reconnect the already-paired accounts.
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
	s.startBackground(func() { s.backfillLoop(loopCtx) })
	return s, nil
}

// Close drops every socket (without unlinking any device) and closes the session store.
func (s *Service) Close() error {
	if s.stopLoop != nil {
		s.stopLoop()
	}
	s.mu.Lock()
	s.closed = true
	for _, a := range s.accts {
		a.stopAccountTimers()
		if a.client != nil {
			a.client.Disconnect()
		}
	}
	if s.pairClient != nil {
		s.pairClient.Disconnect()
	}
	s.mu.Unlock()
	s.stopBackground() // let in-flight backfill/video runs finish before the databases close
	return s.container.Close()
}

func (s *Service) buildClient(dev *wastore.Device) *whatsmeow.Client {
	c := whatsmeow.NewClient(dev, s.wlog)
	c.EnableAutoReconnect = false // galah reconnects with its own backoff (reconnect.go)
	var id types.JID              // whatsmeow clears Store.ID when it drops a removed device, so remember it
	if dev.ID != nil {
		id = *dev.ID
	}
	c.AddEventHandler(func(evt any) {
		switch e := evt.(type) {
		case *events.PairSuccess:
			id = e.ID
			s.onPaired(c, e)
		case *events.LoggedOut:
			s.onLoggedOut(c, id, e)
		default:
			s.handleEvent(c, evt)
		}
	})
	return c
}

func (s *Service) handleEvent(c *whatsmeow.Client, evt any) {
	acc := s.accountOf(c)
	ctx := s.rootContext()
	switch e := evt.(type) {
	case *events.Connected:
		s.onConnected(acc, c)
		if acc != "" {
			_ = s.st.SetAccountStatus(ctx, acc, store.AccountConnected, "")
			if c.Store != nil {
				_ = s.st.SetAccountPushName(ctx, acc, c.Store.PushName)
			}
		}
		s.logf("whatsapp: %s connected", logAcct(acc))
		s.startBackground(func() { s.RunBackfill(ctx) }) // groups already ticked: pick up pending history
	case *events.Disconnected:
		s.logf("whatsapp: %s disconnected", logAcct(acc))
		if acc == "" { // an unfinished pairing: the QR channel reports it
			return
		}
		s.onDisconnected(acc, c)
	case *events.KeepAliveTimeout:
		s.onKeepAliveTimeout(acc, c, e)
	case *events.StreamReplaced, *events.ConnectFailure, *events.ClientOutdated, *events.TemporaryBan, *events.ManualLoginReconnect:
		if acc == "" {
			why := fmt.Sprintf("%T", evt)
			if s.pairClient == c {
				s.mu.Lock()
				s.pairErr = "pairing failed: " + why
				s.mu.Unlock()
			}
			return
		}
		s.onConnectRefused(acc, c, evt)
	case *events.Message:
		go s.process(c, acc, e)
	case *events.HistorySync:
		go s.handleHistory(c, acc, e)
	}
}

func logAcct(acc string) string {
	if acc == "" {
		return "pairing device"
	}
	return "account " + acc
}

// updateAcct changes the running state of acc if c is still its client.
func (s *Service) updateAcct(acc string, c *whatsmeow.Client, f func(*acct)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.accts[acc]; a != nil && a.client == c {
		f(a)
	}
}

// accountOf names the account a client belongs to ("" = an unfinished pairing).
func (s *Service) accountOf(c *whatsmeow.Client) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for jid, a := range s.accts {
		if a.client == c {
			return jid
		}
	}
	if c != nil && c != s.pairClient && c.Store != nil && c.Store.ID != nil {
		return c.Store.ID.ToNonAD().String()
	}
	return ""
}

func (s *Service) process(c *whatsmeow.Client, acc string, e *events.Message) {
	ctx, cancel := context.WithTimeout(withAccount(s.rootContext(), acc), 2*time.Minute)
	defer cancel()
	// Cheap pre-filter so we never even queue work for DMs or chats this account did not tick.
	if !e.Info.IsGroup || !s.chatEnabled(ctx, e.Info.Chat.String()) {
		return
	}
	s.sem <- struct{}{}
	defer func() { <-s.sem }()
	out, err := s.handleMessage(ctx, c, e)
	switch {
	case err != nil:
		s.logf("whatsapp: message %s: %v", e.Info.ID, err)
	case out == OutIngested:
		s.logf("whatsapp: ingested photo from %s in %s", e.Info.PushName, e.Info.Chat)
	}
}

// chatEnabled reports whether the account handling ctx ticked the chat (any account
// when ctx carries none).
func (s *Service) chatEnabled(ctx context.Context, chat string) bool {
	if acc := s.accountJID(ctx); acc != "" {
		return s.st.GroupEnabledFor(ctx, acc, chat)
	}
	return s.st.GroupEnabled(ctx, chat)
}

// includeForwarded is the forwarded setting of the chat for the account handling ctx.
func (s *Service) includeForwarded(ctx context.Context, chat string) bool {
	return s.st.IncludeForwardedFor(ctx, s.accountJID(ctx), chat)
}

// handleMessage decides whether a message is an image worth keeping and ingests it.
func (s *Service) handleMessage(ctx context.Context, dl downloader, e *events.Message) (string, error) {
	if !e.Info.IsGroup {
		return OutNotGroup, nil
	}
	chat := e.Info.Chat.String()
	if !s.chatEnabled(ctx, chat) {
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
		AccountJID: s.accountJID(ctx),
		FileSHA256: fileSHAHex(img),
		TakenAt:    e.Info.Timestamp,
		Forwarded:  isForwarded(img),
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

type accountKey struct{}

// withAccount marks ctx as work for one linked account.
func withAccount(ctx context.Context, acc string) context.Context {
	if acc == "" {
		return ctx
	}
	return context.WithValue(ctx, accountKey{}, acc)
}

// accountJID is the linked WhatsApp account that received a message ("" when unknown):
// the account carried by ctx, else the test hook, else the primary account.
func (s *Service) accountJID(ctx context.Context) string {
	if acc, _ := ctx.Value(accountKey{}).(string); acc != "" {
		return acc
	}
	if s.account != nil {
		return s.account()
	}
	if c := s.primaryClient(); c != nil && c.Store != nil && c.Store.ID != nil {
		return c.Store.ID.ToNonAD().String()
	}
	return ""
}

func firstNonEmpty(v ...string) string {
	for _, x := range v {
		if x != "" {
			return x
		}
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

// primaryClient is a connected client (the account with the lowest JID first), else any
// running client, else nil.
func (s *Service) primaryClient() *whatsmeow.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.accts))
	for k := range s.accts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var fallback *whatsmeow.Client
	for _, k := range keys {
		a := s.accts[k]
		if a.client == nil {
			continue
		}
		if a.connected && a.client.IsConnected() {
			return a.client
		}
		if fallback == nil {
			fallback = a.client
		}
	}
	return fallback
}

// clientFor is the account's client if it is running, else the primary client.
func (s *Service) clientFor(acc string) *whatsmeow.Client {
	s.mu.Lock()
	a := s.accts[acc]
	s.mu.Unlock()
	if a != nil && a.client != nil {
		return a.client
	}
	return s.primaryClient()
}

func (s *Service) defaultSender(ctx context.Context, info types.MessageInfo) string {
	c := s.clientFor(s.accountJID(ctx))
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
	if c := s.clientFor(s.accountJID(ctx)); c != nil && c.IsConnected() {
		if gi, err := c.GetGroupInfo(ctx, jid); err == nil && gi.Name != "" {
			_ = s.st.SetGroupName(ctx, jid.String(), gi.Name)
			return gi.Name
		}
	}
	return ""
}

// ---- admin-facing API ----

// Status reports the overall link state: connected when any account is.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{LastError: s.pairErr}
	connecting := false
	keys := make([]string, 0, len(s.accts))
	for k := range s.accts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		a := s.accts[k]
		if a.client == nil || a.client.Store == nil || a.client.Store.ID == nil {
			continue
		}
		up := a.connected && a.client.IsConnected()
		if !st.Paired || (up && !st.Connected) {
			st.JID, st.PushName = a.client.Store.ID.String(), a.client.Store.PushName
			if st.LastError == "" || up {
				st.LastError = a.lastErr
			}
		}
		st.Paired = true
		st.Connected = st.Connected || up
		connecting = connecting || a.connecting
	}
	switch {
	case s.pairing:
		st.State = StatePairing
	case !st.Paired:
		st.State = StateUnpaired
	case st.Connected:
		st.State = StateConnected
	case connecting:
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

// StartPairing begins linking a new companion device for another (or the same) account.
// It always creates a new device and never touches the accounts already linked. Poll
// CurrentQRPNG for the code.
func (s *Service) StartPairing(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pairClient != nil { // abandon an earlier unfinished pairing attempt
		s.pairClient.Disconnect()
	}
	c := s.buildClient(s.container.NewDevice())
	ch, err := c.GetQRChannel(s.rootContext())
	if err != nil {
		return err
	}
	s.pairClient = c
	s.pairing = true
	s.qr = nil
	s.pairErr = ""
	if err := c.Connect(); err != nil {
		s.pairing, s.pairClient = false, nil
		s.pairErr = err.Error()
		return err
	}
	go s.watchQR(c, ch)
	return nil
}

func (s *Service) watchQR(c *whatsmeow.Client, ch <-chan whatsmeow.QRChannelItem) {
	for item := range ch {
		s.mu.Lock()
		if s.pairClient != c && item.Event != "success" { // superseded
			s.mu.Unlock()
			continue
		}
		switch item.Event {
		case whatsmeow.QRChannelEventCode:
			if png, err := qrcode.Encode(item.Code, qrcode.Medium, 320); err == nil {
				s.qr, s.pairing = png, true
			}
		case "success":
			if s.pairClient == c || s.pairClient == nil {
				s.pairing, s.qr = false, nil
			}
		case "timeout":
			s.pairing, s.qr, s.pairClient = false, nil, nil
			s.pairErr = "pairing timed out - press Pair new account again"
			c.Disconnect()
		default:
			s.pairing, s.qr, s.pairClient = false, nil, nil
			if item.Error != nil {
				s.pairErr = "pairing failed: " + item.Error.Error()
			} else {
				s.pairErr = "pairing failed: " + item.Event
			}
			c.Disconnect()
		}
		s.mu.Unlock()
	}
}

// ListJoinedGroups returns the groups each connected account is in, sorted by name.
func (s *Service) ListJoinedGroups(ctx context.Context) ([]Group, error) {
	s.mu.Lock()
	var live []*acct
	for _, a := range s.accts {
		if a.client != nil && a.client.IsConnected() {
			live = append(live, a)
		}
	}
	s.mu.Unlock()
	if len(live) == 0 {
		return nil, errors.New("whatsapp is not connected")
	}
	var out []Group
	var errs []error
	for _, a := range live {
		gs, err := a.client.GetJoinedGroups(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.jid, err))
			continue
		}
		for _, g := range gs {
			out = append(out, Group{Account: a.jid, JID: g.JID.String(), Name: g.Name})
		}
	}
	if len(out) == 0 && len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name); a != b {
			return a < b
		}
		return out[i].Account < out[j].Account
	})
	return out, nil
}
