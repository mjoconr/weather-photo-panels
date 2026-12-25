package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mjoconr/galah/internal/photos"
	"go.mau.fi/whatsmeow/types"

	"github.com/mjoconr/galah/internal/store"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// Recording media that was not stored
//
// Every image, video or sticker message in a ticked chat that galah does not store gets a
// row in skipped_media: why, how often it was tried, the last error, and (except for
// view-once media) the slim download fields, so /admin can retry the normal CDN download
// later. Nothing is ever sent to WhatsApp for this.

func slimSticker(st *waE2E.StickerMessage) *waE2E.StickerMessage {
	return &waE2E.StickerMessage{
		URL: proto.String(st.GetURL()), DirectPath: proto.String(st.GetDirectPath()), MediaKey: st.GetMediaKey(),
		FileEncSHA256: st.GetFileEncSHA256(), FileSHA256: st.GetFileSHA256(), FileLength: proto.Uint64(st.GetFileLength()),
		Mimetype: proto.String(st.GetMimetype()), MediaKeyTimestamp: proto.Int64(st.GetMediaKeyTimestamp()),
	}
}

func reasonForOutcome(why string) string {
	switch why {
	case OutViewOnce:
		return store.SkipViewOnce
	case OutForwarded:
		return store.SkipForwarded
	case OutTooBig:
		return store.SkipOversize
	}
	return ""
}

// skipReasonForError classifies a failed download or ingest.
func skipReasonForError(err error) string {
	e := err.Error()
	switch {
	case permanentMediaError(err):
		l := strings.ToLower(e)
		if strings.Contains(l, "404") || strings.Contains(l, "410") || strings.Contains(l, "403") ||
			err == whatsmeow.ErrMediaDownloadFailedWith404 || err == whatsmeow.ErrMediaDownloadFailedWith410 || err == whatsmeow.ErrMediaDownloadFailedWith403 {
			return store.SkipExpired
		}
		return store.SkipUnavailable
	case strings.HasPrefix(e, "ingest:"):
		return store.SkipIngest
	}
	return store.SkipDownload
}

// recordSkip stores one not-downloaded message. Failures are logged, never fatal.
func (s *Service) recordSkip(ctx context.Context, e *events.Message, mediaType, reason, via string, media []byte, attempts int, lastErr string, live ...bool) {
	if reason == "" {
		return
	}
	k := store.Skipped{
		ChatJID: e.Info.Chat.String(), MsgID: e.Info.ID, SenderJID: senderJID(e.Info.Sender), SenderName: e.Info.PushName,
		TakenAt: e.Info.Timestamp, MediaType: mediaType, Reason: reason, Attempts: attempts, LastError: lastErr, Media: media, SeenVia: via,
		LivePhoto: len(live) > 0 && live[0], Account: s.accountJID(ctx),
	}
	if err := s.st.RecordSkipped(ctx, k); err != nil {
		s.logf("whatsapp: recording skipped %s %s: %v", mediaType, e.Info.ID, err)
	}
}

func marshalOrNil(m proto.Message) []byte {
	b, err := proto.Marshal(m)
	if err != nil {
		return nil
	}
	return b
}

// recordFiltered notes a media message that a filter rejected. Non-media messages (text,
// edits, ...) are ignored.
func (s *Service) recordFiltered(ctx context.Context, e *events.Message, why, via string, live bool) {
	if e.Message == nil {
		return
	}
	switch {
	case e.Message.GetStickerMessage() != nil && why == OutNoImage && !e.IsEdit:
		s.recordSkip(ctx, e, store.MediaSticker, store.SkipSticker, via, marshalOrNil(slimSticker(e.Message.GetStickerMessage())), 0, "")
	case e.Message.GetVideoMessage() != nil:
		motion := isLiveMotion(e, live)
		reason := reasonForOutcome(why)
		if reason == "" {
			return // e.g. an edit, or the archive switched off
		}
		var media []byte
		if reason != store.SkipViewOnce {
			media = marshalOrNil(slimVideo(e.Message.GetVideoMessage()))
		}
		s.recordSkip(ctx, e, store.MediaVideo, reason, via, media, 0, "", motion)
	case e.Message.GetImageMessage() != nil:
		reason := reasonForOutcome(why)
		if reason == "" {
			return
		}
		var media []byte
		if reason != store.SkipViewOnce {
			media = marshalOrNil(slimImage(e.Message.GetImageMessage()))
		}
		s.recordSkip(ctx, e, store.MediaImage, reason, via, media, 0, "")
	}
}

// recordPendingSkip notes a history image whose backfill gave up or filtered it out.
func (s *Service) recordPendingSkip(ctx context.Context, row store.PendingMedia, reason, lastErr string) {
	if err := s.st.RecordSkipped(ctx, store.Skipped{
		ChatJID: row.GroupJID, MsgID: row.MsgID, SenderJID: row.SenderJID, SenderName: row.PushName, TakenAt: row.TakenAt,
		MediaType: store.MediaImage, Reason: reason, Attempts: row.Attempts, LastError: lastErr, Media: row.Media, SeenVia: "backfill", Account: row.Account,
	}); err != nil {
		s.logf("whatsapp: recording skipped image %s: %v", row.MsgID, err)
	}
}

// recordVideoSkip notes a video that the archive did not store. row.Media still holds the
// download fields (they are dropped from video_archive when the row is finished).
func (s *Service) recordVideoSkip(ctx context.Context, row store.Video, reason, lastErr string) {
	if err := s.st.RecordSkipped(ctx, store.Skipped{
		ChatJID: row.ChatJID, MsgID: row.MsgID, SenderJID: row.SenderJID, SenderName: row.SenderName, TakenAt: row.TakenAt,
		MediaType: store.MediaVideo, Reason: reason, Attempts: row.Attempts, LastError: lastErr, Media: row.Media, SeenVia: "archive", LivePhoto: row.LivePhoto, Account: row.AccountJID,
	}); err != nil {
		s.logf("whatsapp: recording skipped video %s: %v", row.MsgID, err)
	}
}

// RetryResult summarises a manual retry from /admin.
type RetryResult struct {
	Requested int
	Recovered int
	Failed    int
	Skipped   int // not retryable: view-once, no download fields, already recovered, chat not ticked
	Offline   bool
	Notes     []string
}

// RetrySkipped re-attempts the normal CDN download for the selected not-downloaded
// records. It only reads from WhatsApp's media servers: it never sends a message and never
// asks the phone to re-upload anything. Images become photos, videos go to the archive.
func (s *Service) RetrySkipped(ctx context.Context, ids []string) RetryResult {
	var res RetryResult
	res.Requested = len(ids)
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		k, err := s.st.SkippedByID(ctx, id)
		if err != nil {
			res.Skipped++
			continue
		}
		switch {
		case !k.Retryable() || k.MediaType == store.MediaSticker:
			res.Skipped++
			continue
		case !s.st.GroupEnabled(ctx, k.ChatJID):
			res.Skipped++
			res.Notes = append(res.Notes, k.MsgID+": its group is not ticked")
			continue
		}
		dl := s.mediaDownloader("")
		if dl == nil {
			res.Offline = true
			break
		}
		ok, note := s.retryOne(ctx, dl, k)
		switch {
		case ok:
			res.Recovered++
		case note == "offline":
			res.Offline = true
		default:
			res.Failed++
		}
		if res.Offline {
			break
		}
		s.pause(ctx)
	}
	s.logf("whatsapp: manual retry of %d not-downloaded message(s): %d recovered, %d failed, %d not retryable", res.Requested, res.Recovered, res.Failed, res.Skipped)
	return res
}

func (s *Service) retryOne(ctx context.Context, dl downloader, k store.Skipped) (bool, string) {
	fail := func(err error) (bool, string) {
		if errors.Is(err, whatsmeow.ErrNotConnected) || errors.Is(err, whatsmeow.ErrNotLoggedIn) || strings.Contains(err.Error(), "refresh media connections") {
			return false, "offline"
		}
		reason := skipReasonForError(err)
		_ = s.st.SkippedAttempt(ctx, k.ID, reason, err.Error())
		s.logf("whatsapp: manual retry of %s %s failed: %v", k.MediaType, k.MsgID, err)
		return false, err.Error()
	}
	switch k.MediaType {
	case store.MediaImage:
		img := &waE2E.ImageMessage{}
		if err := proto.Unmarshal(k.Media, img); err != nil {
			_ = s.st.SkippedAttempt(ctx, k.ID, store.SkipUnavailable, "corrupt stored media: "+err.Error())
			return false, "corrupt"
		}
		chat, err := types.ParseJID(k.ChatJID)
		if err != nil {
			return false, "bad chat"
		}
		info := types.MessageInfo{MessageSource: types.MessageSource{Chat: chat, IsGroup: true}, ID: k.MsgID, PushName: k.SenderName, Timestamp: k.TakenAt}
		info.Sender, _ = types.ParseJID(k.SenderJID)
		meta := photos.Meta{
			MsgID: k.MsgID, Source: "whatsapp", Sender: s.resolveSender(ctx, info), SenderJID: k.SenderJID,
			Caption: img.GetCaption(), GroupJID: k.ChatJID, GroupName: s.resolveGroup(ctx, chat), ChatType: store.ChatGroup,
			AccountJID: firstNonEmpty(k.Account, s.accountJID(ctx)), FileSHA256: fileSHAHex(img), TakenAt: k.TakenAt, Forwarded: isForwarded(img),
		}
		if s.st.HasMessage(ctx, k.ChatJID, k.MsgID) {
			_ = s.st.MarkSkippedRecovered(ctx, k.ChatJID, k.MsgID)
			return true, ""
		}
		if s.knownFile(ctx, meta) {
			_ = s.st.MarkSkippedDuplicate(ctx, k.ChatJID, k.MsgID)
			return true, ""
		}
		dctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		data, err := dl.Download(dctx, img)
		cancel()
		if err != nil {
			return fail(fmt.Errorf("download: %w", err))
		}
		if _, err := s.ing.Ingest(ctx, data, meta); err != nil {
			if !errors.Is(err, store.ErrDuplicate) {
				return fail(fmt.Errorf("ingest: %w", err))
			}
			_ = s.st.MarkSkippedDuplicate(ctx, k.ChatJID, k.MsgID)
			return true, ""
		}
		_ = s.st.MarkSkippedRecovered(ctx, k.ChatJID, k.MsgID)
		return true, ""
	case store.MediaVideo:
		if s.videoDir == "" {
			return false, "video archive disabled"
		}
		if err := os.MkdirAll(s.videoDir, 0o750); err != nil {
			return false, err.Error()
		}
		vm := &waE2E.VideoMessage{}
		if err := proto.Unmarshal(k.Media, vm); err != nil {
			_ = s.st.SkippedAttempt(ctx, k.ID, store.SkipUnavailable, "corrupt stored media: "+err.Error())
			return false, "corrupt"
		}
		row, err := s.st.VideoByMessage(ctx, k.ChatJID, k.MsgID)
		if err != nil { // filtered before it was queued (e.g. forwarded): queue it now
			if _, err := s.st.AddVideo(ctx, store.Video{
				ChatJID: k.ChatJID, MsgID: k.MsgID, SenderJID: k.SenderJID, SenderName: k.SenderName, Caption: strings.TrimSpace(vm.GetCaption()),
				TakenAt: k.TakenAt, FileSHA256: hexLower(vm.GetFileSHA256()), Mimetype: vm.GetMimetype(), Size: int64(vm.GetFileLength()),
				Seconds: int(vm.GetSeconds()), Width: int(vm.GetWidth()), Height: int(vm.GetHeight()), Thumbnail: vm.GetJPEGThumbnail(), Media: k.Media,
				LivePhoto: k.LivePhoto,
			}); err != nil {
				return false, err.Error()
			}
			if row, err = s.st.VideoByMessage(ctx, k.ChatJID, k.MsgID); err != nil {
				return false, err.Error()
			}
		}
		if row.Status == store.VideoDuplicate {
			_ = s.st.MarkSkippedDuplicate(ctx, k.ChatJID, k.MsgID)
			return true, ""
		}
		if row.Status == store.VideoArchived {
			_ = s.st.MarkSkippedRecovered(ctx, k.ChatJID, k.MsgID)
			return true, ""
		}
		if prev, ok := s.st.ArchivedVideoByFileSHA(ctx, row.FileSHA256); ok && prev.MsgID != row.MsgID { // already held under another message
			_ = s.st.FinishVideo(ctx, row.ID, store.VideoDuplicate, prev.Path, prev.StoredSHA, prev.StoredBytes, "same WhatsApp file hash as message "+prev.MsgID)
			_ = s.st.MarkSkippedDuplicate(ctx, k.ChatJID, k.MsgID)
			return true, ""
		}
		if row.Size > maxVideoBytes {
			_ = s.st.SkippedAttempt(ctx, k.ID, store.SkipOversize, fmt.Sprintf("%d MB is over the %d MB cap", row.Size>>20, maxVideoBytes>>20))
			return false, "oversize"
		}
		if need := uint64(row.Size) + minFreeAfter; s.videoFree() < need {
			return false, "disk"
		}
		name, sum, n, err := s.fetchVideo(ctx, dl, vm, row)
		if err != nil {
			if row.Status == store.VideoPending {
				_, _ = s.st.RetryVideoLater(ctx, row.ID, err.Error(), time.Now().Add(videoBackoff(row.Attempts+1)))
			}
			return fail(err)
		}
		if err := s.st.FinishVideo(ctx, row.ID, store.VideoArchived, name, sum, n, ""); err != nil {
			return false, err.Error()
		}
		_ = s.st.MarkSkippedRecovered(ctx, k.ChatJID, k.MsgID)
		s.logf("whatsapp: manual retry archived video %s as %s", k.MsgID, name)
		return true, ""
	}
	return false, "not retryable"
}

// RecoverForwarded re-queues a group's forwarded photos and videos that were skipped while
// "include forwarded" was off and still have download fields, so they download without
// being forwarded again. It only queues rows; the normal backfill and video workers do the
// CDN downloads (nothing is sent to WhatsApp). Safe to call again.
func (s *Service) RecoverForwarded(ctx context.Context, chat string) (images, videos int) {
	list, err := s.st.ForwardedSkipped(ctx, chat)
	if err != nil {
		s.logf("whatsapp: listing forwarded skips for %s: %v", chat, err)
		return 0, 0
	}
	for _, k := range list {
		switch k.MediaType {
		case store.MediaImage:
			ok, err := s.st.RequeuePendingImage(ctx, k)
			if err != nil {
				s.logf("whatsapp: re-queueing forwarded image %s: %v", k.MsgID, err)
			} else if ok {
				images++
			}
		case store.MediaVideo:
			if s.videoDir == "" {
				continue
			}
			if _, err := s.st.VideoByMessage(ctx, k.ChatJID, k.MsgID); err == nil {
				continue // already queued or archived
			}
			vm := &waE2E.VideoMessage{}
			if proto.Unmarshal(k.Media, vm) != nil {
				continue
			}
			row := store.Video{
				ChatJID: k.ChatJID, MsgID: k.MsgID, SenderJID: k.SenderJID, SenderName: k.SenderName, Caption: strings.TrimSpace(vm.GetCaption()),
				TakenAt: k.TakenAt, FileSHA256: hexLower(vm.GetFileSHA256()), Mimetype: vm.GetMimetype(), Size: int64(vm.GetFileLength()),
				Seconds: int(vm.GetSeconds()), Width: int(vm.GetWidth()), Height: int(vm.GetHeight()), Media: k.Media, LivePhoto: k.LivePhoto,
			}
			if row.Size > maxVideoBytes {
				row.Status = store.VideoOversize
				row.LastError = fmt.Sprintf("%d MB is over the %d MB cap", row.Size>>20, maxVideoBytes>>20)
			}
			if added, err := s.st.AddVideo(ctx, row); err != nil {
				s.logf("whatsapp: re-queueing forwarded video %s: %v", k.MsgID, err)
			} else if added && row.Status != store.VideoOversize {
				videos++
			}
		}
	}
	if images+videos > 0 {
		s.logf("whatsapp: include forwarded switched on for %s: re-queued %d photo(s) and %d video(s)", chat, images, videos)
		s.KickBackfill()
	}
	return images, videos
}
