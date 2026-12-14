package whatsapp

import (
	"context"
	"image/color"

	"google.golang.org/protobuf/proto"
	"path/filepath"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/proto/waE2E"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"

	"github.com/mjoconr/galah/internal/photos"
	"github.com/mjoconr/galah/internal/store"
)

func addDevice(t *testing.T, s *Service, ctx context.Context, user string, dev uint16) types.JID {
	t.Helper()
	d := s.container.NewDevice()
	id := types.JID{User: user, Device: dev, Server: types.DefaultUserServer}
	d.ID = &id
	d.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte("d"), AccountSignature: make([]byte, 64), AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64)}
	if err := d.Save(ctx); err != nil {
		t.Fatal(err)
	}
	return id
}

func multiService(t *testing.T) (*Service, *store.Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	_ = st.EnsureDefaults(ctx)
	c, err := sqlstore.New(ctx, "sqlite", store.DSN(filepath.Join(dir, "wa.db")), waLog.Noop)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	in, err := photos.NewIngestor(st, dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{st: st, ing: in, container: c, logf: t.Logf, rootCtx: ctx}
	s.resolveSender = func(_ context.Context, i types.MessageInfo) string { return i.PushName }
	s.resolveGroup = func(_ context.Context, j types.JID) string { return "Group " + j.User }
	return s, st, ctx
}

func storedIDs(t *testing.T, s *Service, ctx context.Context) map[string]bool {
	t.Helper()
	devs, err := s.storedDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]bool{}
	for _, d := range devs {
		m[d.ID.String()] = true
	}
	return m
}

// Upgrading: the newest stored pairing (:14) becomes the first account and takes over the
// existing group settings unchanged; the stale older row (:13) is never used.
func TestUpgradeAdoptsNewestDeviceAndGroups(t *testing.T) {
	s, st, ctx := multiService(t)
	old := addDevice(t, s, ctx, "61400000001", 13)
	cur := addDevice(t, s, ctx, "61400000001", 14)
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: "1@g.us", Name: "One", Enabled: true})
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: "2@g.us", Name: "Two", Enabled: true})
	_ = st.SetIncludeForwarded(ctx, "2@g.us", true)
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: "3@g.us", Name: "Three", Enabled: false})

	devs, _ := s.storedDevices(ctx)
	if err := s.adoptDevices(ctx, devs); err != nil {
		t.Fatal(err)
	}
	accs, _ := st.Accounts(ctx)
	if len(accs) != 1 || accs[0].DeviceJID != cur.String() || accs[0].JID != cur.ToNonAD().String() || !accs[0].Enabled {
		t.Fatalf("first account should be the newest device %s: %+v", cur, accs)
	}
	acc := accs[0].JID
	for jid, want := range map[string][2]bool{"1@g.us": {true, false}, "2@g.us": {true, true}, "3@g.us": {false, false}} {
		g, ok, _ := st.GroupFor(ctx, acc, jid)
		if !ok || g.Account != acc || g.Enabled != want[0] || g.IncludeForwarded != want[1] {
			t.Errorf("%s after adoption: %+v", jid, g)
		}
	}
	if !storedIDs(t, s, ctx)[old.String()] {
		t.Error("the stale row is left untouched, not deleted")
	}

	// restart: nothing changes, no second account appears
	if err := s.adoptDevices(ctx, devs); err != nil {
		t.Fatal(err)
	}
	if accs, _ = st.Accounts(ctx); len(accs) != 1 || accs[0].DeviceJID != cur.String() {
		t.Fatalf("restart changed accounts: %+v", accs)
	}

	// the current device is logged out by WhatsApp: only this account is marked, and the
	// stale :13 is not used as a fallback
	s.onLoggedOut(nil, cur, &events.LoggedOut{OnConnect: true, Reason: events.ConnectFailureLoggedOut})
	a, _, _ := st.AccountByJID(ctx, acc)
	if a.Status != store.AccountLoggedOut || a.DeviceJID != "" {
		t.Errorf("logged out account: %+v", a)
	}
	if err := s.adoptDevices(ctx, devsAfter(t, s, ctx)); err != nil {
		t.Fatal(err)
	}
	if a, _, _ = st.AccountByJID(ctx, acc); a.DeviceJID != "" || a.Status != store.AccountLoggedOut {
		t.Errorf("stale :13 must not be adopted for a logged-out account: %+v", a)
	}
}

func devsAfter(t *testing.T, s *Service, ctx context.Context) []*wastore.Device {
	d, err := s.storedDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// A 401 / LoggedOut on one account marks only that account logged out.
func TestLoggedOutIsolatedPerAccount(t *testing.T) {
	s, st, ctx := multiService(t)
	da := addDevice(t, s, ctx, "61400000001", 14)
	db := addDevice(t, s, ctx, "61400000002", 5)
	for _, d := range []types.JID{da, db} {
		if _, err := st.SaveAccountDevice(ctx, d.ToNonAD().String(), d.String(), d.User, "", "x"); err != nil {
			t.Fatal(err)
		}
		_ = st.SetAccountStatus(ctx, d.ToNonAD().String(), store.AccountConnected, "")
	}
	ca := whatsmeow.NewClient(deviceOf(t, s, ctx, da), waLog.Noop)
	cb := whatsmeow.NewClient(deviceOf(t, s, ctx, db), waLog.Noop)
	s.accts = map[string]*acct{
		da.ToNonAD().String(): {jid: da.ToNonAD().String(), client: ca, connected: true},
		db.ToNonAD().String(): {jid: db.ToNonAD().String(), client: cb, connected: true},
	}

	s.onLoggedOut(ca, da, &events.LoggedOut{Reason: events.ConnectFailureLoggedOut})

	a, _, _ := st.AccountByJID(ctx, da.ToNonAD().String())
	b, _, _ := st.AccountByJID(ctx, db.ToNonAD().String())
	if a.Status != store.AccountLoggedOut {
		t.Errorf("account A should be logged_out: %+v", a)
	}
	if b.Status != store.AccountConnected || b.DeviceJID != db.String() {
		t.Errorf("account B must be unaffected: %+v", b)
	}
	if r := s.accts[db.ToNonAD().String()]; r == nil || r.client != cb {
		t.Error("account B's client must keep running")
	}
	if r := s.accts[da.ToNonAD().String()]; r == nil || r.client != nil {
		t.Error("account A's client should be dropped")
	}
	ids := storedIDs(t, s, ctx)
	if ids[da.String()] || !ids[db.String()] {
		t.Errorf("only A's device row is removed: %v", ids)
	}
	accs, _ := s.Accounts(ctx)
	warn := map[string]string{}
	for _, x := range accs {
		warn[x.JID] = x.Warning
	}
	if warn[da.ToNonAD().String()] == "" {
		t.Error("logged-out account should carry a warning")
	}
}

func deviceOf(t *testing.T, s *Service, ctx context.Context, id types.JID) *wastore.Device {
	t.Helper()
	devs, _ := s.storedDevices(ctx)
	for _, d := range devs {
		if *d.ID == id {
			return d
		}
	}
	t.Fatal("device not stored", id)
	return nil
}

// Two accounts see the same group: each has its own tick and forwarded setting, and a
// message both receive is stored once, with the first account recorded as its source.
func TestPerAccountGroupsAndCrossAccountDuplicate(t *testing.T) {
	s, st, ctx := multiService(t)
	accA, accB := "61400000001@s.whatsapp.net", "61400000002@s.whatsapp.net"
	g := groupJID.String()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{Account: accA, JID: g, Name: "Shared", Enabled: true})
	_ = st.UpsertGroup(ctx, store.WatchedGroup{Account: accB, JID: g, Name: "Shared", Enabled: false})
	n := 0
	dl := &stubDL{fn: func(string) ([]byte, error) {
		n++
		return tinyJPEG(t, color.RGBA{uint8(10 * n), uint8(250 - 30*n), uint8(40 * n), 255}), nil
	}}

	ev := imgEvent("SHARED-1", func(im *waE2E.ImageMessage) { im.FileSHA256 = []byte{1, 2, 3} }, nil)
	if out, err := s.handleMessage(withAccount(ctx, accB), dl, ev); err != nil || out != OutUnwatched {
		t.Fatalf("B has not ticked the group: %q %v", out, err)
	}
	if out, err := s.handleMessage(withAccount(ctx, accA), dl, ev); err != nil || out != OutIngested {
		t.Fatalf("A: %q %v", out, err)
	}
	id, ok := st.PhotoByMessage(ctx, g, "SHARED-1")
	if !ok {
		t.Fatal("not stored")
	}
	srcs, _ := st.Sources(ctx, id)
	if len(srcs) != 1 || srcs[0].AccountJID != accA {
		t.Fatalf("source account: %+v", srcs)
	}

	// B ticks it too and receives the same message (and the same file under another id)
	_ = st.UpsertGroup(ctx, store.WatchedGroup{Account: accB, JID: g, Enabled: true})
	if out, err := s.handleMessage(withAccount(ctx, accB), dl, ev); err != nil || out != OutDuplicate {
		t.Fatalf("same message via B: %q %v", out, err)
	}
	ev2 := imgEvent("SHARED-B2", func(im *waE2E.ImageMessage) { im.FileSHA256 = []byte{1, 2, 3} }, nil)
	if out, err := s.handleMessage(withAccount(ctx, accB), dl, ev2); err != nil || out != OutDuplicate {
		t.Fatalf("same file via B: %q %v", out, err)
	}
	if n, _, _ := st.CountPhotos(ctx); n != 1 {
		t.Errorf("want 1 photo, have %d", n)
	}

	// forwarded setting per account
	fwd := imgEvent("FWD-1", func(im *waE2E.ImageMessage) {
		im.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true)}
		im.FileSHA256 = []byte{9, 9}
	}, nil)
	_ = st.SetIncludeForwardedFor(ctx, accB, g, true)
	if out, _ := s.handleMessage(withAccount(ctx, accA), dl, fwd); out != OutForwarded {
		t.Errorf("A skips forwarded: %q", out)
	}
	fwd2 := imgEvent("FWD-2", func(im *waE2E.ImageMessage) {
		im.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true)}
		im.FileSHA256 = []byte{8, 8}
	}, nil)
	if out, err := s.handleMessage(withAccount(ctx, accB), dl, fwd2); err != nil || out != OutIngested {
		t.Errorf("B keeps forwarded: %q %v", out, err)
	}
}
