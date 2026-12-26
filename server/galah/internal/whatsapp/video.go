package whatsapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mjoconr/galah/internal/store"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// Video archive
//
// Videos posted in ticked chats are downloaded once and kept as they arrived under the
// video directory (<sha256 of the bytes>.<ext>); a row in video_archive records where each
// came from. Nothing here makes a video appear on a frame. Like images, videos are
// captured both live and from history sync, and are fetched from WhatsApp's CDN only:
// nothing is ever sent, and nothing is marked read.
//
// A candidate is parked in video_archive first (with its download keys), then a single
// worker downloads due rows of ticked chats oldest-first, because the oldest media expires
// first. Transient failures back off and retry; expired media (404/410/403) is final.

const (
	OutNoVideo     = "ignored: not a video"
	OutVideoQueued = "video queued"

	maxVideoBytes    = 300 << 20        // bigger videos are logged and skipped
	maxVideoAttempts = 8                // transient failures before giving up
	videoDLTimeout   = 45 * time.Minute // one download
	videoRetention   = 30 * 24 * time.Hour
	minFreeAfter     = 1 << 30 // keep at least 1 GiB free after a download
)

// fileDownloader is implemented by *whatsmeow.Client: it streams a download to a file
// instead of holding it in memory.
type fileDownloader interface {
	DownloadToFile(ctx context.Context, msg whatsmeow.DownloadableMessage, file whatsmeow.File) error
}

var _ fileDownloader = (*whatsmeow.Client)(nil)

// videoBackoff is the wait before retry n (1-based): 2m, 8m, 32m, 2h, 6h, 6h ...
func videoBackoff(attempt int) time.Duration {
	d := 2 * time.Minute
	for i := 1; i < attempt && d < 6*time.Hour; i++ {
		d *= 4
	}
	if d > 6*time.Hour {
		d = 6 * time.Hour
	}
	return d
}

func slimVideo(v *waE2E.VideoMessage) *waE2E.VideoMessage {
	out := &waE2E.VideoMessage{
		URL:               proto.String(v.GetURL()),
		DirectPath:        proto.String(v.GetDirectPath()),
		MediaKey:          v.GetMediaKey(),
		FileEncSHA256:     v.GetFileEncSHA256(),
		FileSHA256:        v.GetFileSHA256(),
		FileLength:        proto.Uint64(v.GetFileLength()),
		Mimetype:          proto.String(v.GetMimetype()),
		Caption:           proto.String(v.GetCaption()),
		Seconds:           proto.Uint32(v.GetSeconds()),
		Width:             proto.Uint32(v.GetWidth()),
		Height:            proto.Uint32(v.GetHeight()),
		MediaKeyTimestamp: proto.Int64(v.GetMediaKeyTimestamp()),
	}
	return out
}

func videoForwarded(v *waE2E.VideoMessage) bool {
	ci := v.GetContextInfo()
	return ci.GetIsForwarded() || ci.GetForwardingScore() > 0
}

// filterVideo applies the filters for videos and returns the message worth archiving, or
// nil with the reason. View-once videos are never kept.
func (s *Service) filterVideo(ctx context.Context, e *events.Message) (*waE2E.VideoMessage, string) {
	v := e.Message.GetVideoMessage()
	if v == nil || e.IsEdit || e.SourceWebMsg.GetMessage().GetProtocolMessage().GetType() == waE2E.ProtocolMessage_MESSAGE_EDIT {
		return nil, OutNoVideo
	}
	if e.IsViewOnce || e.IsViewOnceV2 || e.IsViewOnceV2Extension || v.GetViewOnce() {
		return nil, OutViewOnce
	}
	if videoForwarded(v) && !s.includeForwarded(ctx, e.Info.Chat.String()) {
		return nil, OutForwarded
	}
	return v, ""
}

func hexLower(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return hex.EncodeToString(b)
}

// videoRow builds the archive row for a video message.
func (s *Service) videoRow(ctx context.Context, e *events.Message, v *waE2E.VideoMessage) (store.Video, error) {
	blob, err := proto.Marshal(slimVideo(v))
	if err != nil {
		return store.Video{}, err
	}
	row := store.Video{
		ChatJID: e.Info.Chat.String(), MsgID: e.Info.ID, SenderJID: senderJID(e.Info.Sender), SenderName: s.resolveSender(ctx, e.Info),
		FromMe: e.Info.IsFromMe, AccountJID: s.accountJID(ctx), Caption: strings.TrimSpace(v.GetCaption()), TakenAt: e.Info.Timestamp,
		FileSHA256: hexLower(v.GetFileSHA256()), Mimetype: v.GetMimetype(), Size: int64(v.GetFileLength()),
		Seconds: int(v.GetSeconds()), Width: int(v.GetWidth()), Height: int(v.GetHeight()), Thumbnail: v.GetJPEGThumbnail(), Media: blob,
	}
	if row.Size > maxVideoBytes {
		row.Status = store.VideoOversize // keep the download fields so a later manual retry is possible
		row.LastError = fmt.Sprintf("%d MB is over the %d MB cap", row.Size>>20, maxVideoBytes>>20)
	}
	return row, nil
}

// captureVideo parks a live video message for the worker.
func (s *Service) captureVideo(ctx context.Context, e *events.Message, v *waE2E.VideoMessage, live bool) (string, error) {
	if s.videoDir == "" {
		return OutNoVideo, nil
	}
	row, err := s.videoRow(ctx, e, v)
	if err != nil {
		return "", err
	}
	if isLiveMotion(e, live) {
		row.LivePhoto, row.ParentMsgID = true, motionParentID(e)
	}
	added, err := s.st.AddVideo(ctx, row)
	if err != nil {
		return "", fmt.Errorf("video: %w", err)
	}
	if !added {
		return OutDuplicate, nil
	}
	if row.Status == store.VideoOversize {
		s.logf("whatsapp: video %s in %s skipped: %s", e.Info.ID, e.Info.Chat, row.LastError)
		if v, err := s.st.VideoByMessage(ctx, row.ChatJID, row.MsgID); err == nil {
			s.recordVideoSkip(ctx, v, store.SkipOversize, row.LastError)
		}
		return OutTooBig, nil
	}
	s.KickVideos()
	return OutVideoQueued, nil
}

// KickVideos runs the video worker in the background (a no-op for a Service without a
// root context, i.e. in tests, which call RunVideos directly).
func (s *Service) KickVideos() {
	if s.rootCtx == nil || s.videoDir == "" {
		return
	}
	s.startBackground(func() { s.RunVideos(s.rootCtx) })
}

// VideoResult summarises one RunVideos.
type VideoResult struct {
	Archived    int
	Duplicate   int
	Oversize    int
	Unavailable int
	Retry       int  // failed, will be retried with backoff
	Deferred    int  // postponed (disk space)
	Offline     bool // not connected: nothing downloaded
}

// RunVideos downloads every due video of the ticked chats. Runs are serialised; a call
// that arrives during a run makes it go round once more.
func (s *Service) RunVideos(ctx context.Context) VideoResult {
	var res VideoResult
	if s.videoDir == "" {
		return res
	}
	if !s.vidRun.TryLock() {
		s.vidAgain.Store(true)
		return res
	}
	defer s.vidRun.Unlock()
	if err := os.MkdirAll(s.videoDir, 0o750); err != nil {
		s.logf("whatsapp: videos: %v", err)
		return res
	}
	if n, err := s.st.PurgeVideoRows(ctx, time.Now().Add(-videoRetention)); err == nil && n > 0 {
		s.logf("whatsapp: videos: purged %d pending video(s) of chats left unticked for %d days", n, int(videoRetention.Hours()/24))
	}
	for {
		s.vidAgain.Store(false)
		s.videoPass(ctx, &res)
		if ctx.Err() != nil || res.Offline || !s.vidAgain.Load() {
			break
		}
	}
	if res.Archived+res.Duplicate+res.Oversize+res.Unavailable+res.Retry+res.Deferred > 0 {
		s.logf("whatsapp: videos: archived %d, duplicate %d, oversize %d, unavailable %d, retry later %d, deferred %d",
			res.Archived, res.Duplicate, res.Oversize, res.Unavailable, res.Retry, res.Deferred)
	}
	return res
}

func (s *Service) videoPass(ctx context.Context, res *VideoResult) {
	rows, err := s.st.DueVideos(ctx, time.Now(), 500)
	if err != nil {
		s.logf("whatsapp: videos: %v", err)
		return
	}
	for _, row := range rows {
		if ctx.Err() != nil || res.Offline {
			return
		}
		s.processVideo(ctx, row, res)
		s.pause(ctx)
	}
}

func (s *Service) videoFree() uint64 {
	if s.freeBytes != nil {
		return s.freeBytes(s.videoDir)
	}
	return diskFree(s.videoDir)
}

func diskFree(dir string) uint64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return ^uint64(0) // unknown: do not block on it
	}
	return uint64(st.Bavail) * uint64(st.Bsize)
}

func videoExt(mime string) string {
	m := strings.ToLower(strings.TrimSpace(strings.SplitN(mime, ";", 2)[0]))
	switch m {
	case "video/3gpp", "video/3gp":
		return "3gp"
	case "video/quicktime":
		return "mov"
	case "video/webm":
		return "webm"
	case "video/x-matroska":
		return "mkv"
	case "video/avi", "video/x-msvideo":
		return "avi"
	}
	return "mp4"
}

func (s *Service) processVideo(ctx context.Context, row store.Video, res *VideoResult) {
	label := fmt.Sprintf("video %s in %s", row.MsgID, row.ChatJID)
	finish := func(status, path, sha string, n int64, why string) {
		if err := s.st.FinishVideo(ctx, row.ID, status, path, sha, n, why); err != nil {
			s.logf("whatsapp: %s: %v", label, err)
		}
	}
	if !s.st.GroupEnabled(ctx, row.ChatJID) {
		return
	}
	if row.Size > maxVideoBytes {
		s.logf("whatsapp: %s skipped: %d MB is over the %d MB cap", label, row.Size>>20, maxVideoBytes>>20)
		s.recordVideoSkip(ctx, row, store.SkipOversize, fmt.Sprintf("%d MB is over the %d MB cap", row.Size>>20, maxVideoBytes>>20))
		finish(store.VideoOversize, "", "", 0, fmt.Sprintf("%d MB is over the %d MB cap", row.Size>>20, maxVideoBytes>>20))
		res.Oversize++
		return
	}
	if prev, ok := s.st.ArchivedVideoByFileSHA(ctx, row.FileSHA256); ok { // a forward of one we already hold
		finish(store.VideoDuplicate, prev.Path, prev.StoredSHA, prev.StoredBytes, "same WhatsApp file hash as message "+prev.MsgID)
		_ = s.st.MarkSkippedDuplicate(ctx, row.ChatJID, row.MsgID) // already held: resolve its not-downloaded record
		res.Duplicate++
		return
	}
	if need := uint64(row.Size) + minFreeAfter; s.videoFree() < need {
		s.logf("whatsapp: %s deferred: only %d MB free, need %d MB (set aside %d MB)", label, s.videoFree()>>20, need>>20, uint64(minFreeAfter)>>20)
		_ = s.st.DeferVideo(ctx, row.ID, "not enough free disk space", time.Now().Add(time.Hour))
		res.Deferred++
		return
	}
	dl := s.mediaDownloader(row.AccountJID)
	if dl == nil {
		res.Offline = true
		return
	}
	vm := &waE2E.VideoMessage{}
	if err := proto.Unmarshal(row.Media, vm); err != nil {
		s.recordVideoSkip(ctx, row, store.SkipUnavailable, "corrupt stored media: "+err.Error())
		finish(store.VideoUnavailable, "", "", 0, "corrupt stored media: "+err.Error())
		res.Unavailable++
		return
	}
	name, sum, n, err := s.fetchVideo(ctx, dl, vm, row)
	if err == nil {
		_ = s.st.MarkSkippedRecovered(ctx, row.ChatJID, row.MsgID)
		finish(store.VideoArchived, name, sum, n, "")
		res.Archived++
		s.logf("whatsapp: archived %s (%d MB) as %s", label, n>>20, name)
		return
	}
	switch {
	case ctx.Err() != nil:
		return
	case permanentMediaError(err):
		s.logf("whatsapp: %s: media expired or no longer available (%v); it cannot be recovered", label, err)
		s.recordVideoSkip(ctx, row, skipReasonForError(err), "media expired: "+err.Error())
		finish(store.VideoUnavailable, "", "", 0, "media expired: "+err.Error())
		res.Unavailable++
	case errors.Is(err, whatsmeow.ErrNotConnected) || errors.Is(err, whatsmeow.ErrNotLoggedIn) || strings.Contains(err.Error(), "refresh media connections"):
		res.Offline = true // says nothing about this video; try again when connected
	default:
		n, _ := s.st.RetryVideoLater(ctx, row.ID, err.Error(), time.Now().Add(videoBackoff(row.Attempts+1)))
		if n >= maxVideoAttempts {
			s.logf("whatsapp: %s: giving up after %d attempts: %v", label, n, err)
			row.Attempts = n
			s.recordVideoSkip(ctx, row, store.SkipGaveUp, fmt.Sprintf("gave up after %d attempts: %v", n, err))
			finish(store.VideoUnavailable, "", "", 0, fmt.Sprintf("gave up after %d attempts: %v", n, err))
			res.Unavailable++
		} else {
			s.logf("whatsapp: %s: download failed (attempt %d, retrying in %s): %v", label, n, videoBackoff(n), err)
			res.Retry++
		}
	}
}

// fetchVideo downloads to a temporary file, then names it by the SHA-256 of its bytes.
func (s *Service) fetchVideo(ctx context.Context, dl downloader, vm *waE2E.VideoMessage, row store.Video) (name, sum string, n int64, err error) {
	tmp, err := os.CreateTemp(s.videoDir, ".incoming-*")
	if err != nil {
		return "", "", 0, err
	}
	tmpName := tmp.Name()
	defer func() {
		tmp.Close()
		if err != nil {
			os.Remove(tmpName)
		}
	}()
	dctx, cancel := context.WithTimeout(ctx, videoDLTimeout)
	defer cancel()
	if fd, ok := dl.(fileDownloader); ok {
		err = fd.DownloadToFile(dctx, vm, tmp)
	} else {
		var data []byte
		if data, err = dl.Download(dctx, vm); err == nil {
			_, err = tmp.Write(data)
		}
	}
	if err != nil {
		return "", "", 0, err
	}
	if _, err = tmp.Seek(0, io.SeekStart); err != nil {
		return "", "", 0, err
	}
	h := sha256.New()
	if n, err = io.Copy(h, tmp); err != nil {
		return "", "", 0, err
	}
	if n == 0 {
		return "", "", 0, errors.New("downloaded file is empty")
	}
	if n > maxVideoBytes {
		return "", "", 0, fmt.Errorf("downloaded %d MB, over the %d MB cap", n>>20, maxVideoBytes>>20)
	}
	if err = tmp.Sync(); err != nil {
		return "", "", 0, err
	}
	sum = hex.EncodeToString(h.Sum(nil))
	name = sum + "." + videoExt(row.Mimetype)
	final := filepath.Join(s.videoDir, name)
	if _, statErr := os.Stat(final); statErr == nil { // identical bytes already on disk
		os.Remove(tmpName)
		return name, sum, n, nil
	}
	if err = os.Chmod(tmpName, 0o640); err != nil {
		return "", "", 0, err
	}
	if err = os.Rename(tmpName, final); err != nil {
		return "", "", 0, err
	}
	return name, sum, n, nil
}
