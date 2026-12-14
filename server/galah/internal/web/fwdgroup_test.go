package web

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/mjoconr/galah/internal/store"
	"github.com/mjoconr/galah/internal/whatsapp"
)

type recoverWA struct {
	*fakeWA
	chats []string
}

func (r *recoverWA) RecoverForwarded(ctx context.Context, chat string) (int, int) {
	r.chats = append(r.chats, chat)
	return 2, 1
}

func TestGroupsIncludeForwardedToggle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	rw := &recoverWA{fakeWA: e.wa}
	e.srv.WA = rw
	e.wa.status = whatsapp.Status{State: whatsapp.StateConnected, Paired: true, Connected: true}
	e.wa.groups = []whatsapp.Group{{JID: "111@g.us", Name: "Post2Galah"}, {JID: "222@g.us", Name: "Family"}}
	for _, g := range []string{"111@g.us", "222@g.us"} {
		_ = e.st.UpsertGroup(ctx, store.WatchedGroup{JID: g, Enabled: true})
	}
	page := e.do("GET", "/admin/groups", nil, nil).Body.String()
	if strings.Count(page, `name="include_forwarded"`) != 2 || strings.Contains(page, `name="include_forwarded" value="111@g.us" checked`) {
		t.Errorf("each group needs an Include forwarded toggle, off by default")
	}
	rec := e.post("/admin/groups", url.Values{"fwd_form": {"1"}, "known": {"111@g.us", "222@g.us"}, "enabled": {"111@g.us", "222@g.us"}, "include_forwarded": {"111@g.us"}})
	if rec.Code != 303 {
		t.Fatalf("save => %d", rec.Code)
	}
	if !e.st.IncludeForwarded(ctx, "111@g.us") || e.st.IncludeForwarded(ctx, "222@g.us") {
		t.Errorf("flags not saved per group")
	}
	if len(rw.chats) != 1 || rw.chats[0] != "111@g.us" {
		t.Errorf("recovery calls: %v", rw.chats)
	}
	if !strings.Contains(rec.Header().Get("Location"), "Re-queued+3") {
		t.Errorf("flash: %s", rec.Header().Get("Location"))
	}
	// saving again unchanged does not re-queue again
	e.post("/admin/groups", url.Values{"fwd_form": {"1"}, "known": {"111@g.us", "222@g.us"}, "enabled": {"111@g.us", "222@g.us"}, "include_forwarded": {"111@g.us"}})
	if len(rw.chats) != 1 {
		t.Errorf("recovery repeated: %v", rw.chats)
	}
	// switching off keeps it off, switching on again re-queues
	e.post("/admin/groups", url.Values{"fwd_form": {"1"}, "known": {"111@g.us", "222@g.us"}, "enabled": {"111@g.us", "222@g.us"}})
	if e.st.IncludeForwarded(ctx, "111@g.us") {
		t.Errorf("switch off not saved")
	}
	e.post("/admin/groups", url.Values{"fwd_form": {"1"}, "known": {"111@g.us", "222@g.us"}, "enabled": {"111@g.us", "222@g.us"}, "include_forwarded": {"111@g.us"}})
	if len(rw.chats) != 2 {
		t.Errorf("recovery on second switch-on: %v", rw.chats)
	}
	// a form without the toggles (older page) leaves flags alone
	e.post("/admin/groups", url.Values{"known": {"111@g.us", "222@g.us"}, "enabled": {"111@g.us"}})
	if !e.st.IncludeForwarded(ctx, "111@g.us") {
		t.Errorf("form without toggles changed the flag")
	}
	page = e.do("GET", "/admin/groups", nil, nil).Body.String()
	if !strings.Contains(page, `name="include_forwarded" value="111@g.us" checked`) {
		t.Errorf("saved toggle not shown checked")
	}
	settings := e.do("GET", "/admin/settings", nil, nil).Body.String()
	if !strings.Contains(settings, "newly ticked groups") || strings.Contains(settings, "Skip forwarded WhatsApp photos") {
		t.Errorf("settings page should show the default-for-new-groups option")
	}
}
