package whatsapp

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mjoconr/galah/internal/store"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

func deviceService(t *testing.T) (*Service, context.Context) {
	t.Helper()
	ctx := context.Background()
	c, err := sqlstore.New(ctx, "sqlite", store.DSN(filepath.Join(t.TempDir(), "wa.db")), waLog.Noop)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	s := &Service{container: c, logf: t.Logf, rootCtx: ctx}
	return s, ctx
}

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

// Regression for "logged out right after a restart": with an old removed pairing and a
// newer valid one in whatsapp.db, whatsmeow's GetFirstDevice returns the OLD row, which the
// server rejects with 401. galah must pick the newest row instead.
func TestConnectsAsNewestStoredDevice(t *testing.T) {
	s, ctx := deviceService(t)
	oldID := addDevice(t, s, ctx, "61400111222", 3)
	newID := addDevice(t, s, ctx, "61400111222", 12)

	first, err := s.container.GetFirstDevice(ctx)
	if err != nil || first.ID == nil || *first.ID != oldID {
		t.Fatalf("premise: whatsmeow's first device is the oldest row (%v, %v)", first.ID, err)
	}
	devs, err := s.devicesNewestFirst(ctx, types.EmptyJID)
	if err != nil || len(devs) != 2 || *devs[0].ID != newID || *devs[1].ID != oldID {
		t.Fatalf("newest first: %v %v", deviceIDs(devs), err)
	}
}

// When the server removes a device, its row is dropped and the next newest is offered.
func TestLoggedOutDropsStaleRowAndOffersNext(t *testing.T) {
	s, ctx := deviceService(t)
	a := addDevice(t, s, ctx, "61400111222", 3)
	b := addDevice(t, s, ctx, "61400111222", 7)
	c := addDevice(t, s, ctx, "61400111222", 12)

	rest, _ := s.devicesNewestFirst(ctx, c) // c was just rejected
	if len(rest) != 2 || *rest[0].ID != b || *rest[1].ID != a {
		t.Fatalf("fallback order: %v", deviceIDs(rest))
	}
	s.dropDevice(ctx, c)
	s.dropDevice(ctx, c) // idempotent
	left, _ := s.devicesNewestFirst(ctx, types.EmptyJID)
	if len(left) != 2 || *left[0].ID != b {
		t.Fatalf("after drop: %v", deviceIDs(left))
	}
	// a locked or banned account does not trigger further logins
	s.onLoggedOut(nil, b, &events.LoggedOut{OnConnect: true, Reason: events.ConnectFailureMainDeviceGone})
	left, _ = s.devicesNewestFirst(ctx, types.EmptyJID)
	if len(left) != 1 || *left[0].ID != a {
		t.Fatalf("after 403: %v", deviceIDs(left))
	}
	// no other device: nothing to fall back to, and no panic with no client
	s.onLoggedOut(nil, a, &events.LoggedOut{OnConnect: true, Reason: events.ConnectFailureLoggedOut})
	if left, _ = s.devicesNewestFirst(ctx, types.EmptyJID); len(left) != 0 {
		t.Fatalf("stale row kept: %v", deviceIDs(left))
	}
}
