package web

import (
	"context"
	"strings"
	"testing"

	"github.com/mjoconr/galah/internal/store"
	"github.com/mjoconr/galah/internal/whatsapp"
)

func TestAdminShowsVideoArchiveCounts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.wa.status = whatsapp.Status{State: whatsapp.StateConnected, Paired: true, Connected: true}
	e.wa.groups = []whatsapp.Group{{JID: "111@g.us", Name: "Family Photos"}}
	add := func(chat, id, status string) {
		if _, err := e.st.AddVideo(ctx, store.Video{ChatJID: chat, MsgID: id, Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	add("111@g.us", "a", store.VideoArchived)
	add("111@g.us", "b", store.VideoPending)
	add("111@g.us", "c", store.VideoUnavailable)
	add("888@g.us", "d", store.VideoPending) // a chat known only from videos still gets a row
	page := e.do("GET", "/admin/groups", nil, nil).Body.String()
	for _, want := range []string{"Video archive: 1 saved", "1 waiting", "1 expired", "tick and save to fetch", `value="888@g.us"`} {
		if !strings.Contains(page, want) {
			t.Errorf("admin page missing %q", want)
		}
	}
}
