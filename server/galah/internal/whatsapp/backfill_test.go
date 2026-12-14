package whatsapp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mjoconr/galah/internal/photos"
	"github.com/mjoconr/galah/internal/store"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// ---- synthetic history sync helpers (no network) ----

var parse = (&whatsmeow.Client{Store: &wastore.Device{}}).ParseWebMessage

const (
	oracle = "1203630000000001@g.us"
	netbal = "1203630000000002@g.us"
)

func imgMsg(mod func(*waE2E.ImageMessage)) *waE2E.Message {
	im := &waE2E.ImageMessage{
		URL: proto.String("https://mmg.whatsapp.net/x"), DirectPath: proto.String("/v/t62/x"), MediaKey: []byte("key-key-key-key-key-key-key-key-"),
		FileEncSHA256: []byte("enc"), FileSHA256: []byte("sha"), FileLength: proto.Uint64(4321), Mimetype: proto.String("image/jpeg"),
		Caption: proto.String("Nan's birthday"), JPEGThumbnail: bytes.Repeat([]byte{1}, 2000),
	}
	if mod != nil {
		mod(im)
	}
	return &waE2E.Message{ImageMessage: im}
}

func webMsg(group, id string, ts int64, push string, msg *waE2E.Message) *waHistorySync.HistorySyncMsg {
	return &waHistorySync.HistorySyncMsg{Message: &waWeb.WebMessageInfo{
		Key:              &waCommon.MessageKey{RemoteJID: proto.String(group), FromMe: proto.Bool(false), ID: proto.String(id), Participant: proto.String("61400111222@s.whatsapp.net")},
		Message:          msg,
		MessageTimestamp: proto.Uint64(uint64(ts)),
		PushName:         proto.String(push),
		Participant:      proto.String("61400111222@s.whatsapp.net"),
	}}
}

func history(t waHistorySync.HistorySync_HistorySyncType, convs ...*waHistorySync.Conversation) *waHistorySync.HistorySync {
	return &waHistorySync.HistorySync{SyncType: t.Enum(), Conversations: convs}
}

func conv(id string, msgs ...*waHistorySync.HistorySyncMsg) *waHistorySync.Conversation {
	return &waHistorySync.Conversation{ID: proto.String(id), Messages: msgs}
}

var base = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC).Unix()

// ---- stub downloader ----

type stubDL struct {
	mu    sync.Mutex
	calls []string
	fn    func(path string) ([]byte, error)
}

func (d *stubDL) Download(_ context.Context, m whatsmeow.DownloadableMessage) ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, m.GetDirectPath())
	return d.fn(m.GetDirectPath())
}

// pathFor gives every message its own direct path so stubs can tell them apart.
func withPath(p string) func(*waE2E.ImageMessage) {
	return func(im *waE2E.ImageMessage) { im.DirectPath = proto.String(p); im.FileSHA256 = []byte(p) }
}

func bfSetup(t *testing.T) (*Service, *store.Store, *fakeIng, *stubDL) {
	t.Helper()
	s, st, ing, _ := setup(t)
	d := &stubDL{fn: func(string) ([]byte, error) { return []byte("jpegbytes"), nil }}
	s.dl = d
	return s, st, ing, d
}

func pendingIDs(t *testing.T, st *store.Store, g string) []string {
	t.Helper()
	rows, err := st.PendingForGroup(context.Background(), g)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.MsgID)
	}
	return ids
}

// ---- tests ----

func TestRequestFullHistoryDeviceProps(t *testing.T) {
	requestFullHistory()
	dp := wastore.DeviceProps
	hs := dp.GetHistorySyncConfig()
	if !dp.GetRequireFullSync() || hs.GetFullSyncDaysLimit() < 365 || hs.GetFullSyncSizeMbLimit() == 0 || hs.GetRecentSyncDaysLimit() < 365 {
		t.Errorf("device props do not ask for full history: full=%v days=%d mb=%d recent=%d",
			dp.GetRequireFullSync(), hs.GetFullSyncDaysLimit(), hs.GetFullSyncSizeMbLimit(), hs.GetRecentSyncDaysLimit())
	}
	if hs.InitialSyncMaxMessagesPerChat != nil {
		t.Error("must not cap messages per chat")
	}
}

func TestCaptureHistoryFilters(t *testing.T) {
	s, st, _, _ := bfSetup(t)
	ctx := context.Background()
	fwd := func(im *waE2E.ImageMessage) { im.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true)} }
	score := func(im *waE2E.ImageMessage) { im.ContextInfo = &waE2E.ContextInfo{ForwardingScore: proto.Uint32(2)} }
	edit := &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(), Key: &waCommon.MessageKey{ID: proto.String("orig")}, EditedMessage: imgMsg(nil)}}
	h := history(waHistorySync.HistorySync_INITIAL_BOOTSTRAP,
		conv(oracle,
			webMsg(oracle, "GOOD1", base, "Sarah", imgMsg(nil)),
			webMsg(oracle, "GOOD2", base+60, "Sarah", imgMsg(withPath("/v/t62/two"))),
			webMsg(oracle, "STICK", base, "Sarah", &waE2E.Message{StickerMessage: &waE2E.StickerMessage{DirectPath: proto.String("/s")}}),
			webMsg(oracle, "FWD", base, "Sarah", imgMsg(fwd)),
			webMsg(oracle, "SCORE", base, "Sarah", imgMsg(score)),
			webMsg(oracle, "VIDEO", base, "Sarah", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}}),
			webMsg(oracle, "TEXT", base, "Sarah", &waE2E.Message{Conversation: proto.String("hi")}),
			webMsg(oracle, "ONCE", base, "Sarah", imgMsg(func(im *waE2E.ImageMessage) { im.ViewOnce = proto.Bool(true) })),
			webMsg(oracle, "HUGE", base, "Sarah", imgMsg(func(im *waE2E.ImageMessage) { im.FileLength = proto.Uint64(500 << 20) })),
			webMsg(oracle, "EDIT", base, "Sarah", edit),
			&waHistorySync.HistorySyncMsg{}, // empty entry must not panic
		),
		conv("61400111222@s.whatsapp.net", webMsg("61400111222@s.whatsapp.net", "DM1", base, "Sarah", imgMsg(nil))),
		conv("status@broadcast", webMsg("status@broadcast", "ST1", base, "Sarah", imgMsg(nil))),
		conv(netbal, webMsg(netbal, "NET1", base, "Coach", imgMsg(nil))),
	)
	stats := s.CaptureHistory(ctx, parse, h)
	if stats.Groups != 2 || stats.Stored != 3 {
		t.Fatalf("stats %+v", stats)
	}
	if got := pendingIDs(t, st, oracle); len(got) != 2 || got[0] != "GOOD1" || got[1] != "GOOD2" {
		t.Errorf("oracle pending: %v", got)
	}
	if got := pendingIDs(t, st, netbal); len(got) != 1 {
		t.Errorf("netball pending: %v", got)
	}
	for _, dm := range []string{"61400111222@s.whatsapp.net", "status@broadcast"} {
		if got := pendingIDs(t, st, dm); len(got) != 0 {
			t.Errorf("non-group %s stored: %v", dm, got)
		}
	}
	for why, want := range map[string]int{OutNoImage: 4, OutForwarded: 2, OutViewOnce: 1, OutTooBig: 1} {
		if stats.Skipped[why] != want {
			t.Errorf("skipped[%q] = %d, want %d (%v)", why, stats.Skipped[why], want, stats.Skipped)
		}
	}
	// what is stored is the slim download info, not the 2 KB thumbnail
	rows, _ := st.PendingForGroup(ctx, oracle)
	img := &waE2E.ImageMessage{}
	if err := proto.Unmarshal(rows[0].Media, img); err != nil {
		t.Fatal(err)
	}
	if img.GetDirectPath() != "/v/t62/x" || string(img.GetMediaKey()) != "key-key-key-key-key-key-key-key-" || string(img.GetFileEncSHA256()) != "enc" ||
		string(img.GetFileSHA256()) != "sha" || img.GetFileLength() != 4321 || img.GetMimetype() != "image/jpeg" || img.GetCaption() != "Nan's birthday" || len(img.GetJPEGThumbnail()) != 0 {
		t.Errorf("stored media: %v", img)
	}
	if rows[0].PushName != "Sarah" || rows[0].SenderJID != "61400111222@s.whatsapp.net" || rows[0].TakenAt.Unix() != base {
		t.Errorf("stored row: %+v", rows[0])
	}
	// capturing the same sync again adds nothing
	if again := s.CaptureHistory(ctx, parse, h); again.Stored != 0 || again.Existing != 3 {
		t.Errorf("re-capture: %+v", again)
	}
}

func TestCaptureHistoryEverySyncTypeAndForwardSetting(t *testing.T) {
	s, st, _, _ := bfSetup(t)
	ctx := context.Background()
	types_ := []waHistorySync.HistorySync_HistorySyncType{
		waHistorySync.HistorySync_INITIAL_BOOTSTRAP, waHistorySync.HistorySync_RECENT, waHistorySync.HistorySync_FULL,
		waHistorySync.HistorySync_ON_DEMAND, waHistorySync.HistorySync_RECENT_CONVERSATIONS_ON_DEMAND,
		waHistorySync.HistorySync_PUSH_NAME, waHistorySync.HistorySync_NON_BLOCKING_DATA,
	}
	for i, ty := range types_ {
		h := history(ty, conv(oracle, webMsg(oracle, fmt.Sprintf("M%d", i), base+int64(i), "Sarah", imgMsg(nil))))
		if got := s.CaptureHistory(ctx, parse, h); got.Stored != 1 || got.SyncType != ty.String() {
			t.Errorf("%v: %+v", ty, got)
		}
	}
	if got := pendingIDs(t, st, oracle); len(got) != len(types_) {
		t.Errorf("pending %v", got)
	}
	// with "skip forwarded" off, forwards are kept like live ingest keeps them
	_ = st.SetSetting(ctx, store.SettingSkipForwarded, "false")
	fw := imgMsg(func(im *waE2E.ImageMessage) {
		im.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true), ForwardingScore: proto.Uint32(4)}
	})
	if got := s.CaptureHistory(ctx, parse, history(waHistorySync.HistorySync_FULL, conv(oracle, webMsg(oracle, "FW", base, "S", fw)))); got.Stored != 1 {
		t.Errorf("forward with setting off: %+v", got)
	}
}

func TestCaptureSkipsMessagesAlreadyIngestedLive(t *testing.T) {
	s, st, _, _ := bfSetup(t)
	ctx := context.Background()
	_ = st.InsertPhoto(ctx, store.Photo{ID: "0000000000000001", MsgID: "LIVE", GroupJID: oracle, OrigSHA256: "o", SHA256: "r", Source: "whatsapp"})
	got := s.CaptureHistory(ctx, parse, history(waHistorySync.HistorySync_RECENT, conv(oracle, webMsg(oracle, "LIVE", base, "S", imgMsg(nil)))))
	if got.Stored != 0 || got.Existing != 1 {
		t.Errorf("%+v", got)
	}
}

func TestBackfillWaitsForTickThenImportsOldestFirst(t *testing.T) {
	s, st, ing, dl := bfSetup(t)
	ctx := context.Background()
	h := history(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, conv(oracle,
		webMsg(oracle, "NEW", base+3000, "Sarah", imgMsg(withPath("/p/new"))),
		webMsg(oracle, "OLD", base, "Alex", imgMsg(withPath("/p/old"))),
		webMsg(oracle, "MID", base+1000, "Sarah", imgMsg(withPath("/p/mid"))),
	))
	s.CaptureHistory(ctx, parse, h)

	// group never seen / unticked: nothing is downloaded, nothing is dropped
	if r := s.RunBackfill(ctx); r != (BackfillResult{}) || len(dl.calls) != 0 {
		t.Fatalf("ran before tick: %+v calls %v", r, dl.calls)
	}
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: oracle, Name: "Family Photos", Enabled: false})
	if r := s.RunBackfill(ctx); r.Imported != 0 || len(dl.calls) != 0 {
		t.Fatalf("ran for unticked group: %+v", r)
	}
	if len(pendingIDs(t, st, oracle)) != 3 {
		t.Fatal("pending rows lost")
	}

	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: oracle, Enabled: true})
	r := s.RunBackfill(ctx)
	if r.Imported != 3 {
		t.Fatalf("result %+v", r)
	}
	if fmt.Sprint(dl.calls) != "[/p/old /p/mid /p/new]" {
		t.Errorf("download order %v", dl.calls)
	}
	if len(ing.metas) != 3 || ing.metas[0].MsgID != "OLD" || ing.metas[1].MsgID != "MID" || ing.metas[2].MsgID != "NEW" {
		t.Fatalf("ingest order %+v", ing.metas)
	}
	m := ing.metas[0]
	if m.Source != "whatsapp" || m.Sender != "Alex" || m.Caption != "Nan's birthday" || m.GroupJID != oracle || m.GroupName != "Family Photos" || m.TakenAt.Unix() != base {
		t.Errorf("meta %+v", m)
	}
	c, _ := st.BackfillCounts(ctx)
	if c[oracle] != (store.BackfillCounts{Imported: 3}) {
		t.Errorf("counts %+v", c[oracle])
	}
	// a second run has nothing to do
	if r := s.RunBackfill(ctx); r != (BackfillResult{}) || len(dl.calls) != 3 {
		t.Errorf("second run %+v calls %d", r, len(dl.calls))
	}
}

func TestBackfillPermanentSkipAndBoundedRetries(t *testing.T) {
	s, st, _, dl := bfSetup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: oracle, Name: "G", Enabled: true})
	s.CaptureHistory(ctx, parse, history(waHistorySync.HistorySync_FULL, conv(oracle,
		webMsg(oracle, "GONE404", base+1, "S", imgMsg(withPath("/p/404"))),
		webMsg(oracle, "GONE410", base+2, "S", imgMsg(withPath("/p/410"))),
		webMsg(oracle, "NOPATH", base+3, "S", imgMsg(withPath("/p/nourl"))),
		webMsg(oracle, "FLAKY", base+4, "S", imgMsg(withPath("/p/flaky"))),
		webMsg(oracle, "FINE", base+5, "S", imgMsg(withPath("/p/fine"))),
	)))
	dl.fn = func(p string) ([]byte, error) {
		switch p {
		case "/p/404":
			return nil, fmt.Errorf("download: %w", whatsmeow.ErrMediaDownloadFailedWith404)
		case "/p/410":
			return nil, whatsmeow.ErrMediaDownloadFailedWith410
		case "/p/nourl":
			return nil, whatsmeow.ErrNoURLPresent
		case "/p/flaky":
			return nil, errors.New("tls handshake timeout")
		}
		return []byte("ok"), nil
	}
	r := s.RunBackfill(ctx)
	if r.Imported != 1 || r.Unavailable != 3 || r.Failed != 1 {
		t.Fatalf("first run %+v", r)
	}
	c, _ := st.BackfillCounts(ctx)
	if c[oracle] != (store.BackfillCounts{Pending: 1, Imported: 1, Unavailable: 3}) {
		t.Fatalf("counts %+v", c[oracle])
	}
	// the 404/410/no-url rows are never tried again; the flaky one is retried a bounded number of times
	for i := 0; i < 10; i++ {
		s.RunBackfill(ctx)
	}
	seen := map[string]int{}
	for _, p := range dl.calls {
		seen[p]++
	}
	if seen["/p/404"] != 1 || seen["/p/410"] != 1 || seen["/p/nourl"] != 1 || seen["/p/fine"] != 1 {
		t.Errorf("permanent failures retried: %v", seen)
	}
	if seen["/p/flaky"] != maxPendingAttempts {
		t.Errorf("flaky attempts = %d, want %d", seen["/p/flaky"], maxPendingAttempts)
	}
	c, _ = st.BackfillCounts(ctx)
	if c[oracle] != (store.BackfillCounts{Imported: 1, Unavailable: 4}) {
		t.Errorf("final counts %+v", c[oracle])
	}
}

func TestBackfillOfflineLeavesRowsUntouched(t *testing.T) {
	s, st, _, _ := bfSetup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: oracle, Enabled: true})
	s.CaptureHistory(ctx, parse, history(waHistorySync.HistorySync_FULL, conv(oracle, webMsg(oracle, "A", base, "S", imgMsg(nil)))))
	// no downloader (client not connected)
	s.dl = nil
	if r := s.RunBackfill(ctx); !r.Offline || r.Imported != 0 {
		t.Errorf("offline run %+v", r)
	}
	// connection trouble mid-run does not burn the row's attempts either
	s.dl = &stubDL{fn: func(string) ([]byte, error) {
		return nil, fmt.Errorf("failed to refresh media connections: %w", whatsmeow.ErrNotConnected)
	}}
	for i := 0; i < 8; i++ {
		s.RunBackfill(ctx)
	}
	rows, _ := st.PendingForGroup(ctx, oracle)
	if len(rows) != 1 || rows[0].Attempts != 0 {
		t.Errorf("rows %+v", rows)
	}
}

func TestBackfillStopsWhenGroupUntickedMidRun(t *testing.T) {
	s, st, _, dl := bfSetup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: oracle, Enabled: true})
	s.CaptureHistory(ctx, parse, history(waHistorySync.HistorySync_FULL, conv(oracle,
		webMsg(oracle, "A", base, "S", imgMsg(withPath("/p/a"))), webMsg(oracle, "B", base+1, "S", imgMsg(withPath("/p/b"))))))
	dl.fn = func(p string) ([]byte, error) {
		_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: oracle, Enabled: false}) // admin unticks while A downloads
		return []byte("x"), nil
	}
	s.RunBackfill(ctx)
	if len(dl.calls) != 1 {
		t.Errorf("downloads after untick: %v", dl.calls)
	}
	if got := pendingIDs(t, st, oracle); len(got) != 1 || got[0] != "B" {
		t.Errorf("pending %v", got)
	}
}

func TestBackfillForwardSettingRecheckedAtProcessing(t *testing.T) {
	s, st, _, dl := bfSetup(t)
	ctx := context.Background()
	_ = st.SetSetting(ctx, store.SettingSkipForwarded, "false")
	fw := imgMsg(func(im *waE2E.ImageMessage) { im.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true)} })
	s.CaptureHistory(ctx, parse, history(waHistorySync.HistorySync_FULL, conv(oracle, webMsg(oracle, "FW", base, "S", fw))))
	_ = st.SetSetting(ctx, store.SettingSkipForwarded, "true") // turned back on before the tick
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: oracle, Enabled: true})
	if r := s.RunBackfill(ctx); r.Skipped != 1 || len(dl.calls) != 0 {
		t.Errorf("%+v calls %v", r, dl.calls)
	}
}

func tinyJPEG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// End to end with the real ingestor: dedupe against live ingest by message id and by hash.
func TestBackfillDedupesAgainstLiveIngest(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	_ = st.EnsureDefaults(ctx)
	in, err := photos.NewIngestor(st, dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{st: st, ing: in, logf: t.Logf}
	s.resolveSender = func(_ context.Context, i types.MessageInfo) string { return i.PushName }
	s.resolveGroup = func(context.Context, types.JID) string { return "G" }
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: oracle, Name: "G", Enabled: true})

	red, blue, green := tinyJPEG(t, color.RGBA{200, 0, 0, 255}), tinyJPEG(t, color.RGBA{0, 0, 200, 255}), tinyJPEG(t, color.RGBA{0, 200, 0, 255})
	live := &stubDL{fn: func(string) ([]byte, error) { return red, nil }}
	// live ingest of message LIVE1 (red) happens first
	ev := imgEvent("LIVE1", nil, nil)
	ev.Info.Chat = mustJID(t, oracle)
	if out, err := s.handleMessage(ctx, live, ev); err != nil || out != OutIngested {
		t.Fatalf("live: %q %v", out, err)
	}
	// history now brings: LIVE1 again (same id), SAMEPIC (red bytes, different id), BLUE and GREEN (new)
	// LIVE1 is dropped at capture because it is already ingested.
	cs := s.CaptureHistory(ctx, parse, history(waHistorySync.HistorySync_FULL, conv(oracle,
		webMsg(oracle, "LIVE1", base, "S", imgMsg(withPath("/p/live1"))),
		webMsg(oracle, "SAMEPIC", base+1, "S", imgMsg(withPath("/p/red"))),
		webMsg(oracle, "BLUE", base+2, "S", imgMsg(withPath("/p/blue"))),
		webMsg(oracle, "GREEN", base+3, "S", imgMsg(withPath("/p/green"))),
	)))
	if cs.Stored != 3 || cs.Existing != 1 {
		t.Fatalf("capture %+v", cs)
	}
	// ...and GREEN arrives live while it is still pending
	live.fn = func(string) ([]byte, error) { return green, nil }
	ev = imgEvent("GREEN", nil, nil)
	ev.Info.Chat = mustJID(t, oracle)
	if out, err := s.handleMessage(ctx, live, ev); err != nil || out != OutIngested {
		t.Fatalf("live green: %q %v", out, err)
	}
	s.dl = &stubDL{fn: func(p string) ([]byte, error) {
		switch p {
		case "/p/red":
			return red, nil
		case "/p/blue":
			return blue, nil
		}
		t.Errorf("unexpected download %s (GREEN is already stored)", p)
		return green, nil
	}}
	r := s.RunBackfill(ctx)
	if r.Imported != 1 || r.Duplicate != 2 {
		t.Fatalf("result %+v", r)
	}
	if v, _, _ := st.CountPhotos(ctx); v != 3 { // red, green (live) + blue (backfill)
		t.Errorf("photos stored = %d, want 3", v)
	}
	if !st.HasMessage(ctx, oracle, "BLUE") {
		t.Error("BLUE should be stored under its message id")
	}
	// SAMEPIC is a hash duplicate of LIVE1's photo: no photo of its own, but remembered as a source of it
	live1, _ := st.PhotoByMessage(ctx, oracle, "LIVE1")
	if id, ok := st.PhotoByMessage(ctx, oracle, "SAMEPIC"); !ok || id != live1 {
		t.Errorf("SAMEPIC should be recorded as a source of the LIVE1 photo: %v %v", id, ok)
	}
	if srcs, _ := st.Sources(ctx, live1); len(srcs) != 2 {
		t.Errorf("LIVE1 photo sources: %+v", srcs)
	}
	c, _ := st.BackfillCounts(ctx)
	if c[oracle] != (store.BackfillCounts{Imported: 1, Duplicate: 2}) {
		t.Errorf("counts %+v", c[oracle])
	}
}

func mustJID(t *testing.T, s string) types.JID {
	t.Helper()
	j, err := types.ParseJID(s)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestBackfillPurgesStaleUntickedRows(t *testing.T) {
	s, st, _, dl := bfSetup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: netbal, Name: "Netball", Enabled: false})
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: oracle, Name: "Family Photos", Enabled: true})
	now := time.Now()
	add := func(g, id string, age time.Duration) {
		if _, err := st.AddPending(ctx, store.PendingMedia{GroupJID: g, MsgID: id, TakenAt: now, CreatedAt: now.Add(-age), Media: mustMedia(t)}); err != nil {
			t.Fatal(err)
		}
	}
	day := 24 * time.Hour
	add(netbal, "stale", 31*day)
	add(netbal, "recent", 29*day)
	add(oracle, "ticked-old", 40*day) // ticked groups are never purged: it is imported instead
	r := s.RunBackfill(ctx)
	if r.Purged != 1 {
		t.Errorf("purged %d, want 1", r.Purged)
	}
	if got := pendingIDs(t, st, netbal); len(got) != 1 || got[0] != "recent" {
		t.Errorf("netball pending after purge: %v", got)
	}
	if r.Imported != 1 || len(dl.calls) != 1 {
		t.Errorf("ticked group: %+v", r)
	}
}

func mustMedia(t *testing.T) []byte {
	t.Helper()
	b, err := proto.Marshal(slimImage(&waE2E.ImageMessage{DirectPath: proto.String("/p/x"), MediaKey: []byte("k")}))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// An unreadable stored blob must not wedge the queue.
func TestBackfillCorruptRowIsUnavailable(t *testing.T) {
	s, st, _, _ := bfSetup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: oracle, Enabled: true})
	_, _ = st.AddPending(ctx, store.PendingMedia{GroupJID: oracle, MsgID: "BAD", TakenAt: time.Now(), Media: []byte{0xff, 0xff, 0xff}})
	if r := s.RunBackfill(ctx); r.Unavailable != 1 {
		t.Errorf("%+v", r)
	}
}

// Historic events reach the handler through handleEvent without a network client.
func TestHandleEventRoutesHistorySync(t *testing.T) {
	s, st, _, _ := bfSetup(t)
	_ = st.UpsertGroup(context.Background(), store.WatchedGroup{JID: oracle, Enabled: true})
	c := &whatsmeow.Client{Store: &wastore.Device{}}
	s.rootCtx = context.Background()
	s.handleHistory(c, "", &events.HistorySync{Data: history(waHistorySync.HistorySync_RECENT,
		conv(oracle, webMsg(oracle, "H1", base, "S", imgMsg(nil))))})
	c2, _ := st.BackfillCounts(context.Background())
	if c2[oracle].Imported != 1 {
		t.Errorf("history event for a ticked group should import right away: %+v", c2[oracle])
	}
	s.handleHistory(c, "", &events.HistorySync{}) // no data: ignored
}
