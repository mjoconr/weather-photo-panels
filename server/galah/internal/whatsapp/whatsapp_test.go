package whatsapp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mjoconr/galah/internal/photos"
	"github.com/mjoconr/galah/internal/store"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

type fakeDL struct {
	mu    sync.Mutex
	calls int
	data  []byte
	err   error
}

func (f *fakeDL) Download(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.data, f.err
}

type fakeIng struct {
	metas []photos.Meta
	err   error
}

func (f *fakeIng) Ingest(_ context.Context, _ []byte, m photos.Meta) (*store.Photo, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.metas = append(f.metas, m)
	return &store.Photo{ID: "x"}, nil
}

func setup(t *testing.T) (*Service, *store.Store, *fakeIng, *fakeDL) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.EnsureDefaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	ing := &fakeIng{}
	s := &Service{st: st, ing: ing, logf: t.Logf}
	s.resolveSender = func(_ context.Context, i types.MessageInfo) string { return i.PushName }
	s.resolveGroup = func(context.Context, types.JID) string { return "Family Photos" }
	return s, st, ing, &fakeDL{data: []byte("jpegbytes")}
}

var groupJID = types.JID{User: "1203630000000001", Server: types.GroupServer}

func imgEvent(id string, mod func(*waE2E.ImageMessage), tweak func(*events.Message)) *events.Message {
	im := &waE2E.ImageMessage{Caption: proto.String("Lunch with Nan"), FileLength: proto.Uint64(1234), Mimetype: proto.String("image/jpeg")}
	if mod != nil {
		mod(im)
	}
	e := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: groupJID, Sender: types.JID{User: "61400111222", Server: types.DefaultUserServer}, IsGroup: true},
			ID:            id, PushName: "Sarah", Timestamp: time.Date(2026, 12, 12, 9, 15, 0, 0, time.UTC),
		},
		Message: &waE2E.Message{ImageMessage: im},
	}
	if tweak != nil {
		tweak(e)
	}
	return e
}

func TestHandleMessageIngestsWatchedGroupImage(t *testing.T) {
	s, st, ing, dl := setup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: groupJID.String(), Name: "Family Photos", Enabled: true})
	out, err := s.handleMessage(ctx, dl, imgEvent("MSG1", nil, nil))
	if err != nil || out != OutIngested {
		t.Fatalf("%q %v", out, err)
	}
	if dl.calls != 1 || len(ing.metas) != 1 {
		t.Fatalf("download calls %d, ingests %d", dl.calls, len(ing.metas))
	}
	m := ing.metas[0]
	if m.MsgID != "MSG1" || m.Source != "whatsapp" || m.Sender != "Sarah" || m.Caption != "Lunch with Nan" ||
		m.GroupJID != groupJID.String() || m.GroupName != "Family Photos" || !m.TakenAt.Equal(time.Date(2026, 12, 12, 9, 15, 0, 0, time.UTC)) {
		t.Errorf("meta: %+v", m)
	}
}

func TestHandleMessageIgnores(t *testing.T) {
	ctx := context.Background()
	fwd := func(im *waE2E.ImageMessage) {
		im.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true), ForwardingScore: proto.Uint32(1)}
	}
	score := func(im *waE2E.ImageMessage) { im.ContextInfo = &waE2E.ContextInfo{ForwardingScore: proto.Uint32(3)} }
	cases := []struct {
		name    string
		watched bool
		skipFwd string // "" keep default (true)
		ev      *events.Message
		want    string
	}{
		{"DM from a contact", true, "", imgEvent("a", nil, func(e *events.Message) {
			e.Info.IsGroup = false
			e.Info.Chat = types.JID{User: "61400111222", Server: types.DefaultUserServer}
		}), OutNotGroup},
		{"group not enabled", false, "", imgEvent("b", nil, nil), OutUnwatched},
		{"text message", true, "", imgEvent("c", nil, func(e *events.Message) {
			e.Message = &waE2E.Message{Conversation: proto.String("hi")}
		}), OutNoImage},
		{"sticker", true, "", imgEvent("d", nil, func(e *events.Message) {
			e.Message = &waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}
		}), OutNoImage},
		{"video", true, "", imgEvent("e", nil, func(e *events.Message) {
			e.Message = &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}}
		}), OutNoVideo},
		{"forwarded flag", true, "", imgEvent("f", fwd, nil), OutForwarded},
		{"forwarding score", true, "", imgEvent("g", score, nil), OutForwarded},
		{"view once", true, "", imgEvent("h", nil, func(e *events.Message) { e.IsViewOnce = true }), OutViewOnce},
		{"edit", true, "", imgEvent("i", nil, func(e *events.Message) { e.IsEdit = true }), OutNoImage},
		{"huge", true, "", imgEvent("j", func(im *waE2E.ImageMessage) { im.FileLength = proto.Uint64(500 << 20) }, nil), OutTooBig},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, st, ing, dl := setup(t)
			if c.watched {
				_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: groupJID.String(), Name: "G", Enabled: true})
			} else {
				_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: groupJID.String(), Name: "G", Enabled: false})
			}
			out, err := s.handleMessage(ctx, dl, c.ev)
			if err != nil || out != c.want {
				t.Fatalf("outcome %q err %v, want %q", out, err, c.want)
			}
			if dl.calls != 0 || len(ing.metas) != 0 {
				t.Errorf("must not download or ingest (downloads=%d ingests=%d)", dl.calls, len(ing.metas))
			}
		})
	}
}

func TestForwardedAllowedWhenSettingOff(t *testing.T) {
	s, st, ing, dl := setup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: groupJID.String(), Name: "G", Enabled: true})
	_ = st.SetIncludeForwarded(ctx, groupJID.String(), true) // per-group flag
	ev := imgEvent("fw", func(im *waE2E.ImageMessage) {
		im.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true)}
	}, nil)
	if out, err := s.handleMessage(ctx, dl, ev); err != nil || out != OutIngested || len(ing.metas) != 1 {
		t.Fatalf("%q %v", out, err)
	}
}

func TestDedupeAndErrors(t *testing.T) {
	s, st, ing, dl := setup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: groupJID.String(), Name: "G", Enabled: true})
	// Ingester says duplicate => reported as duplicate, not an error.
	ing.err = store.ErrDuplicate
	if out, err := s.handleMessage(ctx, dl, imgEvent("m", nil, nil)); err != nil || out != OutDuplicate {
		t.Errorf("dup: %q %v", out, err)
	}
	// Already-seen message id short-circuits before download.
	ing.err = nil
	_ = st.InsertPhoto(ctx, store.Photo{ID: "0000000000000001", MsgID: "SEEN", GroupJID: groupJID.String(), OrigSHA256: "o", SHA256: "r", Source: "whatsapp"})
	before := dl.calls
	if out, _ := s.handleMessage(ctx, dl, imgEvent("SEEN", nil, nil)); out != OutDuplicate || dl.calls != before {
		t.Errorf("seen id: %q downloads %d->%d", out, before, dl.calls)
	}
	// Download failure surfaces as an error.
	dl.err = errors.New("cdn down")
	if _, err := s.handleMessage(ctx, dl, imgEvent("new", nil, nil)); err == nil {
		t.Error("expected download error")
	}
}

func TestFromMeSenderUsesAccountName(t *testing.T) {
	s, st, ing, dl := setup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: groupJID.String(), Name: "G", Enabled: true})
	ev := imgEvent("mine", nil, func(e *events.Message) { e.Info.IsFromMe = true; e.Info.PushName = "" })
	s.resolveSender = s.defaultSender // no client => falls back to generic label, never panics
	if out, err := s.handleMessage(ctx, dl, ev); err != nil || out != OutIngested || ing.metas[0].Sender == "" {
		t.Fatalf("%q %v %+v", out, err, ing.metas)
	}
}

// The service must be able to open whatsmeow's session store on pure-Go SQLite and
// report a sane "unpaired" state without touching the network.
func TestServiceOpensPureGoSessionStore(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	s, err := New(ctx, Options{DBPath: filepath.Join(dir, "whatsapp.db")}, st, &fakeIng{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()
	if err := s.Start(ctx); err != nil {
		t.Fatalf("Start (unpaired) should be a no-op: %v", err)
	}
	if got := s.Status(); got.State != StateUnpaired || got.Paired || got.Connected {
		t.Errorf("status %+v", got)
	}
	if _, ok := s.CurrentQRPNG(); ok {
		t.Error("no QR before pairing")
	}
	if _, err := s.ListJoinedGroups(ctx); err == nil {
		t.Error("ListJoinedGroups must fail when not connected")
	}
	if err := s.Unlink(ctx, "61400000009@s.whatsapp.net"); err != nil {
		t.Errorf("Unlink with nothing linked: %v", err)
	}
	if accs, err := s.Accounts(ctx); err != nil || len(accs) != 0 {
		t.Errorf("accounts %v %v", accs, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "whatsapp.db")); err != nil {
		t.Errorf("whatsapp.db not created: %v", err)
	}
	// (whatsmeow's Upgrade refuses to run unless foreign_keys=1, so New succeeding proves the pragma.)
}

// Static guard: the listener source must never call anything that talks back to WhatsApp chats.
func TestListenerIsReadOnly(t *testing.T) {
	forbidden := []string{".MarkRead(", ".SendPresence(", ".SendChatPresence(", ".SendMessage(", ".SendReaction", ".SetForceActiveDeliveryReceipts(", ".BuildReaction", ".SendMediaRetryReceipt",
		".SendPeerMessage(", ".BuildHistorySyncRequest(", ".SendFBMessage(", ".SendAppState(", ".SetPassive("}
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		for _, bad := range forbidden {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s uses forbidden call %s", f, bad)
			}
		}
	}
}
