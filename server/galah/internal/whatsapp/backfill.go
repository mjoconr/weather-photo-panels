package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mjoconr/galah/internal/photos"
	"github.com/mjoconr/galah/internal/store"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// History backfill
//
// When a device is paired WhatsApp pushes chat history (events.HistorySync). It arrives
// before anyone has ticked a group in /admin, so galah parks every candidate image in
// the pending_media table (group, message id, sender, timestamp and the few download
// fields of the ImageMessage). When a group is ticked - and on startup / reconnect for
// groups that already are - its pending rows are downloaded oldest-first and pushed
// through the normal ingest path (EXIF, render, dedupe by message id or hash).
//
// Still strictly read-only: media is fetched from the CDN only. Expired media (404/410)
// is counted as unavailable and never retried; galah does not ask the phone to re-upload
// it, because that would mean sending a message.

const (
	pendingRetention   = 30 * 24 * time.Hour // unticked groups lose their pending rows after this
	maxPendingAttempts = 5                   // transient failures before a row is given up on
	backfillInterval   = 20 * time.Minute    // retry + purge cadence
	defaultPace        = 200 * time.Millisecond
)

var devicePropsOnce sync.Once

// requestFullHistory asks the phone for as much history as the protocol lets a companion
// ask for. WhatsApp decides what it actually sends. It must run before pairing because
// the props are part of the registration payload.
func requestFullHistory() {
	devicePropsOnce.Do(func() {
		wastore.SetOSInfo("Linux", [3]uint32{6, 1, 0})
		dp := wastore.DeviceProps
		dp.RequireFullSync = proto.Bool(true)
		dp.PlatformType = waCompanionReg.DeviceProps_CHROME.Enum() // appear as Chrome on Linux in Linked Devices
		if dp.HistorySyncConfig == nil {
			dp.HistorySyncConfig = &waCompanionReg.DeviceProps_HistorySyncConfig{}
		}
		hs := dp.HistorySyncConfig
		hs.FullSyncDaysLimit = proto.Uint32(3650)    // ten years
		hs.FullSyncSizeMbLimit = proto.Uint32(10240) // matches StorageQuotaMb
		hs.StorageQuotaMb = proto.Uint32(10240)
		hs.RecentSyncDaysLimit = proto.Uint32(3650)
		hs.InitialSyncMaxMessagesPerChat = nil // no per-chat cap
	})
}

// ParseFunc is whatsmeow's Client.ParseWebMessage (swappable for tests).
type ParseFunc func(chat types.JID, wm *waWeb.WebMessageInfo) (*events.Message, error)

// CaptureStats describes what one history sync contributed.
type CaptureStats struct {
	SyncType      string
	Conversations int
	Groups        int
	Messages      int
	Stored        int            // new pending rows
	Existing      int            // already ingested live or already pending
	VideoStored   int            // new video archive rows
	VideoExisting int            // videos already known
	Skipped       map[string]int // by filter outcome
}

// filterImage applies the filters shared by live ingest and history capture and returns
// the image message worth keeping, or nil with the reason.
func (s *Service) filterImage(ctx context.Context, e *events.Message) (*waE2E.ImageMessage, string) {
	img := e.Message.GetImageMessage() // stickers are a different message type and never match
	if img == nil || e.IsEdit || e.SourceWebMsg.GetMessage().GetProtocolMessage().GetType() == waE2E.ProtocolMessage_MESSAGE_EDIT {
		return nil, OutNoImage
	}
	if e.IsViewOnce || e.IsViewOnceV2 || e.IsViewOnceV2Extension || img.GetViewOnce() {
		return nil, OutViewOnce
	}
	if isForwarded(img) && !s.includeForwarded(ctx, e.Info.Chat.String()) {
		return nil, OutForwarded
	}
	if img.GetFileLength() > maxMediaBytes {
		return nil, OutTooBig
	}
	return img, ""
}

func isForwarded(img *waE2E.ImageMessage) bool {
	ci := img.GetContextInfo()
	return ci.GetIsForwarded() || ci.GetForwardingScore() > 0
}

// slimImage keeps only what is needed to download and caption the image.
func slimImage(img *waE2E.ImageMessage) *waE2E.ImageMessage {
	out := &waE2E.ImageMessage{
		URL:               proto.String(img.GetURL()),
		DirectPath:        proto.String(img.GetDirectPath()),
		MediaKey:          img.GetMediaKey(),
		FileEncSHA256:     img.GetFileEncSHA256(),
		FileSHA256:        img.GetFileSHA256(),
		FileLength:        proto.Uint64(img.GetFileLength()),
		Mimetype:          proto.String(img.GetMimetype()),
		Caption:           proto.String(img.GetCaption()),
		MediaKeyTimestamp: proto.Int64(img.GetMediaKeyTimestamp()),
	}
	if isForwarded(img) {
		out.ContextInfo = &waE2E.ContextInfo{
			IsForwarded:     proto.Bool(img.GetContextInfo().GetIsForwarded()),
			ForwardingScore: proto.Uint32(img.GetContextInfo().GetForwardingScore()),
		}
	}
	return out
}

// CaptureHistory stores the candidate images of one history sync (any sync type) in
// pending_media. Only group conversations are looked at; nothing is downloaded here.
func (s *Service) CaptureHistory(ctx context.Context, parse ParseFunc, h *waHistorySync.HistorySync) CaptureStats {
	st := CaptureStats{SyncType: h.GetSyncType().String(), Skipped: map[string]int{}}
	for _, conv := range h.GetConversations() {
		st.Conversations++
		jid, err := types.ParseJID(conv.GetID())
		if err != nil || jid.Server != types.GroupServer {
			continue // DMs, status, newsletters, broadcast lists
		}
		st.Groups++
		for _, hm := range conv.GetMessages() {
			wm := hm.GetMessage()
			if wm == nil {
				continue
			}
			st.Messages++
			e, err := parse(jid, wm)
			if err != nil || e == nil || !e.Info.IsGroup {
				st.Skipped["unparsable"]++
				continue
			}
			live := unwrapAssociated(e) // the motion part of a live photo arrives wrapped
			if e.Message.GetVideoMessage() != nil && s.videoDir != "" {
				s.captureHistoryVideo(ctx, e, &st, live)
				continue
			}
			img, why := s.filterImage(ctx, e)
			if img == nil {
				st.Skipped[why]++
				s.recordFiltered(ctx, e, why, "history", live)
				continue
			}
			if s.st.HasMessage(ctx, jid.String(), e.Info.ID) {
				st.Existing++ // already ingested live
				continue
			}
			blob, err := proto.Marshal(slimImage(img))
			if err != nil {
				st.Skipped["unserialisable"]++
				continue
			}
			ok, err := s.st.AddPending(ctx, store.PendingMedia{
				GroupJID: jid.String(), MsgID: e.Info.ID, SenderJID: e.Info.Sender.String(), PushName: e.Info.PushName,
				FromMe: e.Info.IsFromMe, TakenAt: e.Info.Timestamp, Media: blob, Account: s.accountJID(ctx),
			})
			switch {
			case err != nil:
				s.logf("whatsapp: history: store %s: %v", e.Info.ID, err)
			case ok:
				st.Stored++
			default:
				st.Existing++
			}
		}
	}
	return st
}

func (s *Service) handleHistory(c *whatsmeow.Client, acc string, e *events.HistorySync) {
	if e == nil || e.Data == nil {
		return
	}
	ctx := withAccount(s.rootContext(), acc)
	st := s.CaptureHistory(ctx, c.ParseWebMessage, e.Data)
	s.logf("whatsapp: history sync %s: %d conversations (%d groups), %d messages, %d new candidate photos, %d already known, skipped %v",
		st.SyncType, st.Conversations, st.Groups, st.Messages, st.Stored, st.Existing, st.Skipped)
	if st.VideoStored > 0 {
		s.logf("whatsapp: history sync %s: %d new videos queued for the archive (%d already known)", st.SyncType, st.VideoStored, st.VideoExisting)
		s.KickVideos()
	}
	if st.Stored > 0 {
		s.RunBackfill(ctx) // processes only groups that are already ticked
	}
}

// captureHistoryVideo parks a video from a history sync (no download here).
func (s *Service) captureHistoryVideo(ctx context.Context, e *events.Message, st *CaptureStats, live bool) {
	v, why := s.filterVideo(ctx, e)
	if v == nil {
		st.Skipped[why]++
		s.recordFiltered(ctx, e, why, "history", live)
		return
	}
	row, err := s.videoRow(ctx, e, v)
	if err != nil {
		st.Skipped["unserialisable"]++
		return
	}
	if isLiveMotion(e, live) {
		row.LivePhoto, row.ParentMsgID = true, motionParentID(e)
	}
	switch added, err := s.st.AddVideo(ctx, row); {
	case err != nil:
		s.logf("whatsapp: history: video %s: %v", e.Info.ID, err)
	case !added:
		st.VideoExisting++
	default:
		st.VideoStored++
		if row.Status == store.VideoOversize {
			s.logf("whatsapp: video %s in %s skipped: %s", e.Info.ID, e.Info.Chat, row.LastError)
			s.recordVideoSkip(ctx, row, store.SkipOversize, row.LastError)
		}
	}
}

func (s *Service) rootContext() context.Context {
	if s.rootCtx != nil {
		return s.rootCtx
	}
	return context.Background()
}

// KickBackfill processes pending rows of ticked groups in the background (called when
// groups are saved in /admin).
func (s *Service) KickBackfill() {
	s.startBackground(func() { s.RunBackfill(s.rootContext()) })
	s.KickVideos()
}

// BackfillResult summarises one RunBackfill.
type BackfillResult struct {
	Imported    int
	Duplicate   int
	Unavailable int
	Skipped     int
	Failed      int // transient failures left pending
	Purged      int64
	Offline     bool // not connected: nothing downloaded
}

func (r *BackfillResult) add(o BackfillResult) {
	r.Imported += o.Imported
	r.Duplicate += o.Duplicate
	r.Unavailable += o.Unavailable
	r.Skipped += o.Skipped
	r.Failed += o.Failed
	r.Offline = r.Offline || o.Offline
}

// RunBackfill purges stale rows, then processes every ticked group's pending rows. Runs
// are serialised, and it is idempotent: calling it when nothing is pending is cheap.
func (s *Service) RunBackfill(ctx context.Context) BackfillResult {
	s.bfRun.Lock()
	defer s.bfRun.Unlock()
	var res BackfillResult
	if n, err := s.st.PurgePending(ctx, time.Now().Add(-pendingRetention)); err != nil {
		s.logf("whatsapp: backfill purge: %v", err)
	} else if n > 0 {
		res.Purged = n
		s.logf("whatsapp: backfill: purged %d pending photo(s) from groups left unticked for %d days", n, int(pendingRetention.Hours()/24))
	}
	s.KickVideos() // the retry cadence and every reconnect also cover the video archive
	groups, err := s.st.PendingEnabledGroups(ctx)
	if err != nil {
		s.logf("whatsapp: backfill: %v", err)
		return res
	}
	for _, g := range groups {
		if ctx.Err() != nil {
			break
		}
		r := s.processGroup(ctx, g)
		res.add(r)
		if r.Imported+r.Duplicate+r.Unavailable+r.Skipped+r.Failed > 0 {
			s.logf("whatsapp: backfill %s: imported %d, duplicate %d, unavailable %d, skipped %d, retry later %d",
				g, r.Imported, r.Duplicate, r.Unavailable, r.Skipped, r.Failed)
		}
		if r.Offline {
			break
		}
	}
	return res
}

func (s *Service) backfillLoop(ctx context.Context) {
	t := time.NewTicker(backfillInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.RunBackfill(ctx)
		}
	}
}

// mediaDownloader is the account's client if it is connected, else any connected client
// (media keys work with any account's media connection), else nil.
func (s *Service) mediaDownloader(acc string) downloader {
	if s.dl != nil {
		return s.dl
	}
	if c := s.clientFor(acc); c != nil && c.IsConnected() {
		return c
	}
	if c := s.primaryClient(); c != nil && c.IsConnected() {
		return c
	}
	return nil
}

// permanentMediaError reports download errors that will never succeed on retry. The
// CDN answers 404/410 for media past its retention; 403 is an expired/invalid URL.
func permanentMediaError(err error) bool {
	return errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith403) ||
		errors.Is(err, whatsmeow.ErrNoURLPresent) ||
		errors.Is(err, whatsmeow.ErrInvalidMediaHMAC) ||
		errors.Is(err, whatsmeow.ErrInvalidMediaEncSHA256) ||
		errors.Is(err, whatsmeow.ErrInvalidMediaSHA256) ||
		errors.Is(err, whatsmeow.ErrTooShortFile)
}

func (s *Service) processGroup(ctx context.Context, groupJID string) BackfillResult {
	var res BackfillResult
	rows, err := s.st.PendingForGroup(ctx, groupJID)
	if err != nil {
		s.logf("whatsapp: backfill %s: %v", groupJID, err)
		return res
	}
	if len(rows) == 0 {
		return res
	}
	dl := s.mediaDownloader("")
	if dl == nil {
		res.Offline = true
		return res
	}
	chat, err := types.ParseJID(groupJID)
	if err != nil {
		return res
	}
	for _, row := range rows {
		if ctx.Err() != nil || !s.st.GroupEnabled(ctx, groupJID) { // shut down, or unticked meanwhile
			return res
		}
		finish := func(status, why string) {
			if err := s.st.FinishPending(ctx, groupJID, row.MsgID, status, why); err != nil {
				s.logf("whatsapp: backfill %s: %v", row.MsgID, err)
			}
		}
		if s.st.HasMessage(ctx, groupJID, row.MsgID) { // ingested live meanwhile
			_ = s.st.MarkSkippedRecovered(ctx, groupJID, row.MsgID)
			finish(store.BackfillDuplicate, "")
			res.Duplicate++
			continue
		}
		img := &waE2E.ImageMessage{}
		if err := proto.Unmarshal(row.Media, img); err != nil {
			s.recordPendingSkip(ctx, row, store.SkipUnavailable, "corrupt stored media: "+err.Error())
			finish(store.BackfillUnavailable, "corrupt stored media: "+err.Error())
			res.Unavailable++
			continue
		}
		if isForwarded(img) && !s.st.IncludeForwardedFor(ctx, row.Account, row.GroupJID) {
			s.recordPendingSkip(ctx, row, store.SkipForwarded, OutForwarded)
			finish(store.BackfillSkipped, OutForwarded)
			res.Skipped++
			continue
		}
		info := types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, IsGroup: true, IsFromMe: row.FromMe},
			ID:            row.MsgID, PushName: row.PushName, Timestamp: row.TakenAt,
		}
		info.Sender, _ = types.ParseJID(row.SenderJID)
		meta := photos.Meta{
			MsgID: row.MsgID, Source: "whatsapp", Sender: s.resolveSender(ctx, info), SenderJID: senderJID(info.Sender),
			Caption: img.GetCaption(), GroupJID: groupJID, GroupName: s.resolveGroup(ctx, chat), ChatType: store.ChatGroup,
			AccountJID: firstNonEmpty(row.Account, s.accountJID(ctx)), FileSHA256: fileSHAHex(img), TakenAt: row.TakenAt, Forwarded: isForwarded(img),
		}
		if s.knownFile(ctx, meta) { // same picture already held: just remember this source
			_ = s.st.MarkSkippedDuplicate(ctx, groupJID, row.MsgID)
			finish(store.BackfillDuplicate, "")
			res.Duplicate++
			continue
		}
		dctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		data, err := dl.Download(dctx, img)
		cancel()
		if err == nil {
			_, err = s.ing.Ingest(ctx, data, meta)
			if err == nil {
				_ = s.st.MarkSkippedRecovered(ctx, groupJID, row.MsgID)
				finish(store.BackfillImported, "")
				res.Imported++
				s.pause(ctx)
				continue
			}
			if errors.Is(err, store.ErrDuplicate) {
				_ = s.st.MarkSkippedDuplicate(ctx, groupJID, row.MsgID)
				finish(store.BackfillDuplicate, "")
				res.Duplicate++
				continue
			}
			err = fmt.Errorf("ingest: %w", err)
		}
		switch {
		case ctx.Err() != nil:
			return res
		case permanentMediaError(err):
			s.recordPendingSkip(ctx, row, skipReasonForError(err), err.Error())
			finish(store.BackfillUnavailable, err.Error())
			res.Unavailable++
		case errors.Is(err, whatsmeow.ErrNotConnected) || errors.Is(err, whatsmeow.ErrNotLoggedIn) ||
			strings.Contains(err.Error(), "refresh media connections"):
			res.Offline = true // connection trouble says nothing about this photo; try again later
			return res
		default:
			n, _ := s.st.BumpPending(ctx, groupJID, row.MsgID, err.Error())
			if n >= maxPendingAttempts {
				row.Attempts = n
				reason := store.SkipGaveUp
				if strings.HasPrefix(err.Error(), "ingest:") {
					reason = store.SkipIngest
				}
				s.recordPendingSkip(ctx, row, reason, fmt.Sprintf("gave up after %d attempts: %v", n, err))
				finish(store.BackfillUnavailable, fmt.Sprintf("gave up after %d attempts: %v", n, err))
				res.Unavailable++
			} else {
				res.Failed++
			}
		}
		s.pause(ctx)
	}
	return res
}

func (s *Service) pause(ctx context.Context) {
	if s.pace <= 0 {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(s.pace):
	}
}
