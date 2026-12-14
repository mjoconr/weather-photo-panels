package whatsapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mjoconr/galah/internal/store"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// vidSetup is a Service with a ticked group, an empty video directory and a stub downloader
// that serves the bytes in files[path].
func vidSetup(t *testing.T) (*Service, *store.Store, *fakeIng, *stubDL, map[string][]byte) {
	t.Helper()
	s, st, ing, _ := setup(t)
	files := map[string][]byte{}
	d := &stubDL{fn: func(p string) ([]byte, error) {
		if b, ok := files[p]; ok {
			return b, nil
		}
		return nil, errors.New("no such file")
	}}
	s.dl = d
	s.videoDir = filepath.Join(t.TempDir(), "videos")
	s.freeBytes = func(string) uint64 { return 1 << 40 }
	_ = st.UpsertGroup(context.Background(), store.WatchedGroup{JID: groupJID.String(), Name: "Family Photos", Enabled: true})
	return s, st, ing, d, files
}

func vidEvent(id, path string, mod func(*waE2E.VideoMessage), tweak func(*events.Message)) *events.Message {
	vm := &waE2E.VideoMessage{
		DirectPath: proto.String(path), FileSHA256: []byte(path), FileEncSHA256: []byte("enc"), MediaKey: []byte("key-key-key-key-key-key-key-key-"),
		FileLength: proto.Uint64(2048), Mimetype: proto.String("video/mp4"), Seconds: proto.Uint32(17), Caption: proto.String(" Nan blowing candles "),
		Width: proto.Uint32(720), Height: proto.Uint32(1280), JPEGThumbnail: []byte("thumb-bytes"),
	}
	if mod != nil {
		mod(vm)
	}
	e := imgEvent(id, nil, func(e *events.Message) {
		e.Message = &waE2E.Message{VideoMessage: vm}
		if tweak != nil {
			tweak(e)
		}
	})
	return e
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestLiveVideoIsQueuedThenArchived(t *testing.T) {
	s, st, ing, dl, files := vidSetup(t)
	ctx := context.Background()
	content := []byte("not-really-an-mp4-but-bytes")
	files["/v/one"] = content

	out, err := s.handleMessage(ctx, dl, vidEvent("V1", "/v/one", nil, nil))
	if err != nil || out != OutVideoQueued {
		t.Fatalf("outcome %q err %v", out, err)
	}
	if len(dl.calls) != 0 {
		t.Fatal("capture must not download")
	}
	row, err := st.VideoByMessage(ctx, groupJID.String(), "V1")
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != store.VideoPending || row.SenderName != "Sarah" || row.SenderJID != "61400111222@s.whatsapp.net" || row.Caption != "Nan blowing candles" ||
		row.Mimetype != "video/mp4" || row.Size != 2048 || row.Seconds != 17 || row.Width != 720 || row.Height != 1280 ||
		string(row.Thumbnail) != "thumb-bytes" || row.FileSHA256 != hex.EncodeToString([]byte("/v/one")) || len(row.Media) == 0 || row.TakenAt.IsZero() {
		t.Fatalf("row: %+v", row)
	}

	res := s.RunVideos(ctx)
	if res.Archived != 1 || len(dl.calls) != 1 {
		t.Fatalf("result %+v calls %v", res, dl.calls)
	}
	row, _ = st.Video(ctx, row.ID)
	want := sum(content) + ".mp4"
	if row.Status != store.VideoArchived || row.Path != want || row.StoredSHA != sum(content) || row.StoredBytes != int64(len(content)) || len(row.Media) != 0 {
		t.Fatalf("archived row: %+v", row)
	}
	got, err := os.ReadFile(filepath.Join(s.videoDir, want))
	if err != nil || string(got) != string(content) {
		t.Fatalf("stored file: %q %v", got, err)
	}
	if ents, _ := os.ReadDir(s.videoDir); len(ents) != 1 {
		t.Errorf("temp files left behind: %v", ents)
	}
	if len(ing.metas) != 0 {
		t.Error("a video must not become a photo (yet)")
	}
	if c, _ := st.VideoCounts(ctx); c.Archived != 1 || c.Bytes != int64(len(content)) {
		t.Errorf("counts %+v", c)
	}
	// nothing left to do
	if again := s.RunVideos(ctx); again.Archived != 0 || len(dl.calls) != 1 {
		t.Errorf("second run %+v calls %d", again, len(dl.calls))
	}
}

func TestVideoDedupe(t *testing.T) {
	s, st, _, dl, files := vidSetup(t)
	ctx := context.Background()
	files["/v/a"] = []byte("clip-a")
	if out, _ := s.handleMessage(ctx, dl, vidEvent("A", "/v/a", nil, nil)); out != OutVideoQueued {
		t.Fatal(out)
	}
	if out, _ := s.handleMessage(ctx, dl, vidEvent("A", "/v/a", nil, nil)); out != OutDuplicate { // same chat + message id
		t.Errorf("same message again: %q", out)
	}
	// the same file forwarded as another message (forward flag off for this test)
	_ = st.SetIncludeForwarded(ctx, groupJID.String(), true) // per-group flag
	fwd := func(vm *waE2E.VideoMessage) { vm.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true)} }
	if out, _ := s.handleMessage(ctx, dl, vidEvent("B", "/v/a", fwd, nil)); out != OutVideoQueued {
		t.Fatalf("forward: %q", out)
	}
	res := s.RunVideos(ctx)
	if res.Archived != 1 || res.Duplicate != 1 || len(dl.calls) != 1 {
		t.Fatalf("result %+v calls %v", res, dl.calls)
	}
	a, _ := st.VideoByMessage(ctx, groupJID.String(), "A")
	b, _ := st.VideoByMessage(ctx, groupJID.String(), "B")
	// both were sent at the same time, so either one may be processed first
	archived, dup := a, b
	if a.Status == store.VideoDuplicate {
		archived, dup = b, a
	}
	if archived.Status != store.VideoArchived || dup.Status != store.VideoDuplicate || dup.Path != archived.Path || archived.Path == "" {
		t.Errorf("a=%+v b=%+v", a, b)
	}
	if ents, _ := os.ReadDir(s.videoDir); len(ents) != 1 {
		t.Errorf("want one file, have %v", ents)
	}
	// identical bytes under a different WhatsApp hash share the stored file too
	files["/v/c"] = []byte("clip-a")
	_, _ = s.handleMessage(ctx, dl, vidEvent("C", "/v/c", nil, nil))
	if res := s.RunVideos(ctx); res.Archived != 1 {
		t.Fatalf("%+v", res)
	}
	c, _ := st.VideoByMessage(ctx, groupJID.String(), "C")
	if c.Path != a.Path {
		t.Errorf("same bytes, different names: %s vs %s", c.Path, a.Path)
	}
	if ents, _ := os.ReadDir(s.videoDir); len(ents) != 1 {
		t.Errorf("want one file, have %v", ents)
	}
}

func TestVideoFilters(t *testing.T) {
	s, st, ing, dl, _ := vidSetup(t)
	ctx := context.Background()
	fwd := func(vm *waE2E.VideoMessage) { vm.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true)} }
	cases := []struct {
		name string
		ev   *events.Message
		want string
	}{
		{"view once flag", vidEvent("1", "/v/1", nil, func(e *events.Message) { e.IsViewOnce = true }), OutViewOnce},
		{"view once field", vidEvent("2", "/v/2", func(vm *waE2E.VideoMessage) { vm.ViewOnce = proto.Bool(true) }, nil), OutViewOnce},
		{"forwarded", vidEvent("3", "/v/3", fwd, nil), OutForwarded},
		{"edit", vidEvent("4", "/v/4", nil, func(e *events.Message) { e.IsEdit = true }), OutNoVideo},
		{"too big", vidEvent("5", "/v/5", func(vm *waE2E.VideoMessage) { vm.FileLength = proto.Uint64(400 << 20) }, nil), OutTooBig},
		{"unticked chat", vidEvent("6", "/v/6", nil, func(e *events.Message) { e.Info.Chat.User = "999" }), OutUnwatched},
	}
	for _, c := range cases {
		if out, err := s.handleMessage(ctx, dl, c.ev); err != nil || out != c.want {
			t.Errorf("%s: %q %v, want %q", c.name, out, err, c.want)
		}
	}
	// only the oversize video leaves a row (so it is not looked at again), and it is never downloaded
	if c, _ := st.VideoCounts(ctx); c.Oversize != 1 || c.Pending+c.Archived != 0 {
		t.Errorf("counts %+v", c)
	}
	s.RunVideos(ctx)
	if len(dl.calls) != 0 || len(ing.metas) != 0 {
		t.Errorf("downloads %v ingests %d", dl.calls, len(ing.metas))
	}
	// without a video directory the feature is off
	s.videoDir = ""
	if out, _ := s.handleMessage(ctx, dl, vidEvent("7", "/v/7", nil, nil)); out != OutNoVideo {
		t.Errorf("disabled: %q", out)
	}
}

func TestVideoRetryExpiryAndOffline(t *testing.T) {
	s, st, _, dl, files := vidSetup(t)
	ctx := context.Background()
	mk := func(id string) store.Video {
		if _, err := s.handleMessage(ctx, dl, vidEvent(id, "/v/"+id, nil, nil)); err != nil {
			t.Fatal(err)
		}
		r, _ := st.VideoByMessage(ctx, groupJID.String(), id)
		return r
	}

	// transient failure: backs off, is not retried before its time, and eventually gives up
	flaky := mk("flaky")
	for i := 1; i <= maxVideoAttempts; i++ {
		before := len(dl.calls)
		res := s.RunVideos(ctx)
		r, _ := st.Video(ctx, flaky.ID)
		if i < maxVideoAttempts {
			if res.Retry != 1 || r.Status != store.VideoPending || r.Attempts != i || !r.NextAttempt.After(time.Now()) {
				t.Fatalf("attempt %d: %+v row %+v", i, res, r)
			}
			if s.RunVideos(ctx); len(dl.calls) != before+1 {
				t.Fatalf("retried before its time (calls %d)", len(dl.calls))
			}
			if err := st.DeferVideo(ctx, flaky.ID, r.LastError, time.Now().Add(-time.Second)); err != nil { // fast-forward the clock
				t.Fatal(err)
			}
		} else if r.Status != store.VideoUnavailable || !strings.Contains(r.LastError, "gave up") {
			t.Fatalf("final: %+v row %+v", res, r)
		}
	}

	// expired media: final at once, with a clear note
	gone := mk("gone")
	files["/v/gone"] = nil
	s.dl = &stubDL{fn: func(string) ([]byte, error) { return nil, whatsmeow.ErrMediaDownloadFailedWith410 }}
	if res := s.RunVideos(ctx); res.Unavailable != 1 {
		t.Fatalf("%+v", res)
	}
	g, _ := st.Video(ctx, gone.ID)
	if g.Status != store.VideoUnavailable || !strings.Contains(g.LastError, "media expired") || len(g.Media) != 0 {
		t.Errorf("expired row %+v", g)
	}

	// not connected: nothing is spent
	off := mk("off")
	s.dl = nil
	s.client = nil
	if res := s.RunVideos(ctx); !res.Offline {
		t.Fatalf("%+v", res)
	}
	if o, _ := st.Video(ctx, off.ID); o.Status != store.VideoPending || o.Attempts != 0 {
		t.Errorf("offline row %+v", o)
	}
}

func TestVideoDiskGuard(t *testing.T) {
	s, st, _, dl, files := vidSetup(t)
	ctx := context.Background()
	files["/v/d"] = []byte("disk")
	_, _ = s.handleMessage(ctx, dl, vidEvent("D", "/v/d", nil, nil))
	s.freeBytes = func(string) uint64 { return 100 << 20 }
	if res := s.RunVideos(ctx); res.Deferred != 1 || len(dl.calls) != 0 {
		t.Fatalf("%+v", res)
	}
	r, _ := st.VideoByMessage(ctx, groupJID.String(), "D")
	if r.Status != store.VideoPending || r.Attempts != 0 || !r.NextAttempt.After(time.Now()) {
		t.Fatalf("%+v", r)
	}
	_ = st.DeferVideo(ctx, r.ID, "", time.Now().Add(-time.Second))
	s.freeBytes = func(string) uint64 { return 50 << 30 }
	if res := s.RunVideos(ctx); res.Archived != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestHistoryVideosAreCapturedAndFetchedOnTick(t *testing.T) {
	s, st, ing, dl, files := vidSetup(t)
	ctx := context.Background()
	other := "1203630000000009@g.us" // not ticked yet
	once := func(vm *waE2E.VideoMessage) { vm.ViewOnce = proto.Bool(true) }
	vmsg := func(path string, mod func(*waE2E.VideoMessage)) *waE2E.Message {
		return &waE2E.Message{VideoMessage: vidEvent("x", path, mod, nil).Message.VideoMessage}
	}
	files["/v/h1"], files["/v/h2"] = []byte("history-1"), []byte("history-2")
	h := history(waHistorySync.HistorySync_INITIAL_BOOTSTRAP,
		conv(other,
			webMsg(other, "H1", base, "Sarah", vmsg("/v/h1", nil)),
			webMsg(other, "H2", base+10, "Sarah", vmsg("/v/h2", nil)),
			webMsg(other, "HONCE", base+20, "Sarah", vmsg("/v/h3", once)),
			webMsg(other, "HBIG", base+30, "Sarah", vmsg("/v/h4", func(vm *waE2E.VideoMessage) { vm.FileLength = proto.Uint64(301 << 20) })),
			webMsg(other, "HIMG", base+40, "Sarah", imgMsg(nil)),
		),
	)
	stats := s.CaptureHistory(ctx, parse, h)
	if stats.VideoStored != 3 || stats.Stored != 1 || stats.Skipped[OutViewOnce] != 1 {
		t.Fatalf("stats %+v", stats)
	}
	if again := s.CaptureHistory(ctx, parse, h); again.VideoStored != 0 || again.VideoExisting != 3 {
		t.Errorf("repeat: %+v", again)
	}
	// the keys are parked, so an unticked chat downloads nothing
	if res := s.RunVideos(ctx); res.Archived != 0 || len(dl.calls) != 0 {
		t.Fatalf("unticked: %+v %v", res, dl.calls)
	}
	if err := st.UpsertGroup(ctx, store.WatchedGroup{JID: other, Name: "Other", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	res := s.RunVideos(ctx)
	if res.Archived != 2 || res.Oversize != 0 { // the oversize row was already final at capture
		t.Fatalf("ticked: %+v", res)
	}
	r, _ := st.VideoByMessage(ctx, other, "H1")
	if r.Status != store.VideoArchived || r.TakenAt.Unix() != base || r.SenderName != "Sarah" {
		t.Errorf("%+v", r)
	}
	if c, _ := st.VideoCounts(ctx); c.Archived != 2 || c.Oversize != 1 {
		t.Errorf("counts %+v", c)
	}
	if len(ing.metas) != 0 {
		t.Errorf("ingested %d", len(ing.metas))
	}
	// oldest first
	if len(dl.calls) != 2 || dl.calls[0] != "/v/h1" || dl.calls[1] != "/v/h2" {
		t.Errorf("order %v", dl.calls)
	}
}

// fileDL is a downloader that can stream straight to a file, like *whatsmeow.Client.
type fileDL struct {
	mu     sync.Mutex
	toFile int
	data   []byte
}

func (f *fileDL) Download(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
	return nil, errors.New("byte download must not be used")
}
func (f *fileDL) DownloadToFile(_ context.Context, _ whatsmeow.DownloadableMessage, file whatsmeow.File) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.toFile++
	_, err := file.Write(f.data)
	return err
}

func TestVideoStreamsToFileWhenPossible(t *testing.T) {
	s, st, _, dl, _ := vidSetup(t)
	ctx := context.Background()
	fd := &fileDL{data: []byte("streamed")}
	s.dl = fd
	_, _ = s.handleMessage(ctx, dl, vidEvent("S", "/v/s", func(vm *waE2E.VideoMessage) { vm.Mimetype = proto.String("video/quicktime") }, nil))
	if res := s.RunVideos(ctx); res.Archived != 1 || fd.toFile != 1 {
		t.Fatalf("%+v toFile %d", res, fd.toFile)
	}
	r, _ := st.VideoByMessage(ctx, groupJID.String(), "S")
	if r.Path != sum([]byte("streamed"))+".mov" {
		t.Errorf("path %q", r.Path)
	}
}

func TestVideoBackoffAndExt(t *testing.T) {
	want := []time.Duration{2 * time.Minute, 8 * time.Minute, 32 * time.Minute, 128 * time.Minute, 6 * time.Hour, 6 * time.Hour}
	for i, w := range want {
		if got := videoBackoff(i + 1); got != w {
			t.Errorf("backoff(%d) = %s, want %s", i+1, got, w)
		}
	}
	for in, want := range map[string]string{"video/mp4": "mp4", "": "mp4", "video/3gpp": "3gp", "Video/QuickTime; x=y": "mov", "video/webm": "webm", "weird": "mp4"} {
		if got := videoExt(in); got != want {
			t.Errorf("videoExt(%q) = %q, want %q", in, got, want)
		}
	}
}
