package whatsapp

import (
	"context"
	"image/color"
	"path/filepath"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/mjoconr/galah/internal/photos"
	"github.com/mjoconr/galah/internal/store"
)

func realService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	_ = st.EnsureDefaults(ctx)
	in, err := photos.NewIngestor(st, dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{st: st, ing: in, logf: t.Logf}
	s.resolveSender = func(_ context.Context, i types.MessageInfo) string { return i.PushName }
	s.resolveGroup = func(_ context.Context, j types.JID) string { return "Group " + j.User }
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: groupJID.String(), Name: "G1", Enabled: true})
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: "120363000000000002@g.us", Name: "G2", Enabled: true})
	return s, st
}

func TestLiveIngestRecordsSourceAndAccount(t *testing.T) {
	ctx := context.Background()
	s, st := realService(t)
	s.account = func() string { return "61411111111@s.whatsapp.net" }
	dl := &stubDL{fn: func(string) ([]byte, error) { return tinyJPEG(t, color.RGBA{200, 0, 0, 255}), nil }}
	ev := imgEvent("LIVE-A", func(im *waE2E.ImageMessage) { im.FileSHA256 = []byte{0xAB, 0xCD} }, nil)
	if out, err := s.handleMessage(ctx, dl, ev); err != nil || out != OutIngested {
		t.Fatalf("%q %v", out, err)
	}
	id, ok := st.PhotoByMessage(ctx, groupJID.String(), "LIVE-A")
	if !ok {
		t.Fatal("not stored")
	}
	srcs, _ := st.Sources(ctx, id)
	if len(srcs) != 1 {
		t.Fatalf("sources: %+v", srcs)
	}
	x := srcs[0]
	if x.ChatJID != groupJID.String() || x.ChatType != store.ChatGroup || x.ChatName != "Group "+groupJID.User || x.SenderJID != "61400111222@s.whatsapp.net" ||
		x.SenderName != "Sarah" || x.MsgID != "LIVE-A" || x.AccountJID != "61411111111@s.whatsapp.net" || x.FileSHA256 != "abcd" {
		t.Fatalf("source: %+v", x)
	}
}

func TestSameMessageThroughSecondAccountIsNotReimported(t *testing.T) {
	ctx := context.Background()
	s, st := realService(t)
	dl := &stubDL{fn: func(string) ([]byte, error) { return tinyJPEG(t, color.RGBA{0, 160, 0, 255}), nil }}
	s.account = func() string { return "phone" }
	if out, err := s.handleMessage(ctx, dl, imgEvent("M-1", nil, nil)); err != nil || out != OutIngested {
		t.Fatalf("%q %v", out, err)
	}
	// the owner re-pairs to her mother's phone; the same message arrives again (even re-encoded)
	s.account = func() string { return "mother" }
	dl.fn = func(string) ([]byte, error) { return tinyJPEG(t, color.RGBA{10, 10, 240, 255}), nil }
	if out, err := s.handleMessage(ctx, dl, imgEvent("M-1", nil, nil)); err != nil || out != OutDuplicate {
		t.Fatalf("%q %v", out, err)
	}
	if v, _, _ := st.CountPhotos(ctx); v != 1 {
		t.Fatalf("photos: %d", v)
	}
}

func TestForwardedFileIsNotDownloadedAgain(t *testing.T) {
	ctx := context.Background()
	s, st := realService(t)
	dl := &stubDL{fn: func(string) ([]byte, error) { return tinyJPEG(t, color.RGBA{200, 0, 0, 255}), nil }}
	sha := func(im *waE2E.ImageMessage) { im.FileSHA256 = []byte("same-file") }
	if out, err := s.handleMessage(ctx, dl, imgEvent("F-1", sha, nil)); err != nil || out != OutIngested {
		t.Fatalf("%q %v", out, err)
	}
	n := len(dl.calls)
	g2 := imgEvent("F-2", sha, func(e *events.Message) { e.Info.Chat = mustJID(t, "120363000000000002@g.us") })
	if out, err := s.handleMessage(ctx, dl, g2); err != nil || out != OutDuplicate {
		t.Fatalf("%q %v", out, err)
	}
	if len(dl.calls) != n {
		t.Fatal("downloaded a file whose hash we already hold")
	}
	id, _ := st.PhotoByMessage(ctx, groupJID.String(), "F-1")
	srcs, _ := st.Sources(ctx, id)
	if len(srcs) != 2 || srcs[1].ChatJID != "120363000000000002@g.us" {
		t.Fatalf("sources: %+v", srcs)
	}
	_ = proto.String
}
