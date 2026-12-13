package web

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mjoconr/galah/internal/store"
	"github.com/mjoconr/galah/internal/whatsapp"
)

func TestAdminShowsBackfillStatusAndKicksOnSave(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.wa.status = whatsapp.Status{State: whatsapp.StateConnected, Paired: true, Connected: true}
	e.wa.groups = []whatsapp.Group{{JID: "111@g.us", Name: "Family Photos"}}
	now := time.Now()
	for _, id := range []string{"a", "b", "c", "d"} {
		if _, err := e.st.AddPending(ctx, store.PendingMedia{GroupJID: "111@g.us", MsgID: id, TakenAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	// a group known only from history (not in the joined list) also gets a row
	_, _ = e.st.AddPending(ctx, store.PendingMedia{GroupJID: "999@g.us", MsgID: "z", TakenAt: now})
	_ = e.st.FinishPending(ctx, "111@g.us", "a", store.BackfillImported, "")
	_ = e.st.FinishPending(ctx, "111@g.us", "b", store.BackfillUnavailable, "404")
	_ = e.st.FinishPending(ctx, "111@g.us", "c", store.BackfillDuplicate, "")

	page := e.do("GET", "/admin/groups", nil, nil).Body.String()
	for _, want := range []string{"History backfill: 1 pending", "1 imported", "1 unavailable", "1 already had", "tick and save to import", `value="999@g.us"`} {
		if !strings.Contains(page, want) {
			t.Errorf("admin page missing %q", want)
		}
	}
	if e.wa.kicks != 0 {
		t.Fatal("no backfill before any group is saved")
	}
	// saving with nothing ticked does not start a backfill; ticking does
	e.post("/admin/groups", url.Values{"known": {"111@g.us"}})
	if e.wa.kicks != 0 {
		t.Errorf("kicked with nothing ticked: %d", e.wa.kicks)
	}
	e.post("/admin/groups", url.Values{"known": {"111@g.us"}, "enabled": {"111@g.us"}})
	if e.wa.kicks != 1 {
		t.Errorf("backfill kicks after ticking = %d, want 1", e.wa.kicks)
	}
	page = e.do("GET", "/admin/groups", nil, nil).Body.String()
	if !strings.Contains(page, `value="111@g.us" checked`) {
		t.Error("ticked group should render checked")
	}
}
