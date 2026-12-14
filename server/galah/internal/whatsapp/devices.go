package whatsapp

import (
	"context"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// Which stored device to connect as
//
// whatsapp.db can hold more than one device row: whatsmeow only removes a row when it
// learns that the server dropped the device (or on an explicit unlink), so a device that
// was removed from the phone while galah was stopped leaves a stale row behind, and every
// new pairing adds another row. whatsmeow's GetFirstDevice has no ORDER BY and returns the
// OLDEST row, so after a re-pair a restart would connect as the stale, removed device. The
// server answers that login with "401: logged out from another device", whatsmeow deletes
// that row, and galah shows "unpaired" although the newer, valid pairing is still stored.
//
// So galah connects as the newest row, and if the server says a device is gone it drops
// that row and falls back to the next newest one. Nothing here sends anything to
// WhatsApp except the normal login of a device that was already paired.

// devicesNewestFirst lists the stored devices, newest pairing first. GetAllDevices returns
// rows in insertion order (rowid order) because its query has no ORDER BY.
func (s *Service) devicesNewestFirst(ctx context.Context, exclude types.JID) ([]*store.Device, error) {
	all, err := s.container.GetAllDevices(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.Device, 0, len(all))
	for i := len(all) - 1; i >= 0; i-- {
		d := all[i]
		if d.ID == nil || (!exclude.IsEmpty() && *d.ID == exclude) {
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

func deviceIDs(devs []*store.Device) []string {
	ids := make([]string, 0, len(devs))
	for _, d := range devs {
		ids = append(ids, d.ID.String())
	}
	return ids
}

// dropDevice removes one stored device row that the server has said is gone (idempotent:
// whatsmeow normally already did this).
func (s *Service) dropDevice(ctx context.Context, id types.JID) {
	if id.IsEmpty() {
		return
	}
	all, err := s.container.GetAllDevices(ctx)
	if err != nil {
		return
	}
	for _, d := range all {
		if d.ID != nil && *d.ID == id {
			if err := s.container.DeleteDevice(ctx, d); err != nil {
				s.logf("whatsapp: could not remove stale device %s: %v", id, err)
			} else {
				s.logf("whatsapp: removed stale device %s from the session store", id)
			}
		}
	}
}

// onLoggedOut runs after the server said device id is gone. If an older pairing is still
// stored, connect as that instead of leaving galah unpaired.
func (s *Service) onLoggedOut(c *whatsmeow.Client, id types.JID, e *events.LoggedOut) {
	ctx := s.rootContext()
	s.logf("whatsapp: device %s was removed by the server (reason %v, on connect: %v)", id, e.Reason, e.OnConnect)
	s.dropDevice(ctx, id)
	if e.Reason != events.ConnectFailureLoggedOut {
		return // locked/banned/other: do not try more logins
	}
	rest, err := s.devicesNewestFirst(ctx, id)
	if err != nil || len(rest) == 0 {
		s.logf("whatsapp: no other stored device to fall back to (%v): relink from /admin/whatsapp", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != c { // unlinked or superseded meanwhile
		return
	}
	s.logf("whatsapp: falling back to stored device %s (stored: %v)", rest[0].ID, deviceIDs(rest))
	s.client = s.buildClient(rest[0])
	if err := s.connectLocked(); err != nil {
		s.logf("whatsapp: fallback connect: %v", err)
	}
}
