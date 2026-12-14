package web

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/mjoconr/galah/internal/store"
	"github.com/mjoconr/galah/internal/whatsapp"
)

func TestGroupsAlwaysShowCounts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.wa.status = whatsapp.Status{State: whatsapp.StateConnected, Paired: true, Connected: true}
	e.wa.groups = []whatsapp.Group{{JID: "111@g.us", Name: "Group A"}, {JID: "222@g.us", Name: "Group B"}}
	for _, g := range []string{"111@g.us", "222@g.us"} {
		_ = e.st.UpsertGroup(ctx, store.WatchedGroup{JID: g, Enabled: true})
	}
	// Group A has photos that arrived live, but no history or video rows
	if err := e.st.InsertPhoto(ctx, store.Photo{ID: "aaaaaaaaaaaaaaaa", MsgID: "m1", OrigSHA256: "o1", SHA256: "s1", Source: "whatsapp", GroupJID: "111@g.us", ChatType: store.ChatGroup}); err != nil {
		t.Fatal(err)
	}
	page := e.do("GET", "/admin/groups", nil, nil).Body.String()
	for _, want := range []string{"Photos: 1 stored &middot; 0 hidden &middot; 0 duplicates &middot; last photo", "Photos: 0 stored &middot; 0 hidden &middot; 0 duplicates &middot; last photo none yet",
		"Video archive: 0 saved &middot; 0 waiting", "History backfill: 0 pending &middot; 0 imported &middot; 0 unavailable", "0 not downloaded", "Live photos: 0 motion part(s) saved"} {
		if !strings.Contains(page, want) {
			t.Errorf("groups page missing %q", want)
		}
	}
	if strings.Count(page, "Photos: ") != 2 {
		t.Errorf("every group should show its photo counts")
	}
}

type retryWA struct {
	*fakeWA
	ids []string
}

func (r *retryWA) RetrySkipped(ctx context.Context, ids []string) whatsapp.RetryResult {
	r.ids = append(r.ids, ids...)
	return whatsapp.RetryResult{Requested: len(ids), Recovered: len(ids)}
}

func TestNotDownloadedViewAndExport(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_ = e.st.UpsertGroup(ctx, store.WatchedGroup{JID: "111@g.us", Name: "Group A", Enabled: true})
	add := func(id, reason, typ string, media []byte, live bool) {
		if err := e.st.RecordSkipped(ctx, store.Skipped{ChatJID: "111@g.us", MsgID: id, SenderName: "Alex", MediaType: typ, Reason: reason, Media: media, LivePhoto: live, Attempts: 1}); err != nil {
			t.Fatal(err)
		}
	}
	add("EXP1", store.SkipExpired, store.MediaImage, []byte("k"), false)
	add("ONCE1", store.SkipViewOnce, store.MediaImage, nil, false)
	add("MOTION1", store.SkipExpired, store.MediaVideo, []byte("k"), true)

	page := e.do("GET", "/admin/not-downloaded?chat=111@g.us", nil, nil).Body.String()
	for _, want := range []string{"EXP1", "ONCE1", "MOTION1", "live photo", "view-once: metadata only", "Retry download of selected", "Export CSV", "Export JSON"} {
		if !strings.Contains(page, want) {
			t.Errorf("not-downloaded page missing %q", want)
		}
	}
	page = e.do("GET", "/admin/not-downloaded?reason=view_once", nil, nil).Body.String()
	if strings.Contains(page, "EXP1") || !strings.Contains(page, "ONCE1") {
		t.Error("reason filter")
	}
	groups := e.do("GET", "/admin/groups", nil, nil).Body.String()
	if !strings.Contains(groups, "3 not downloaded") {
		t.Error("groups page should link the count")
	}

	csv := e.do("GET", "/admin/not-downloaded/export?chat=111@g.us", nil, nil)
	if csv.Code != 200 || !strings.Contains(csv.Body.String(), "message_id") || !strings.Contains(csv.Body.String(), "EXP1") || !strings.HasPrefix(csv.Header().Get("Content-Type"), "text/csv") {
		t.Errorf("csv: %d %s", csv.Code, csv.Body.String())
	}
	js := e.do("GET", "/admin/not-downloaded/export?format=json", nil, nil)
	var items []map[string]any
	if err := json.Unmarshal(js.Body.Bytes(), &items); err != nil || len(items) != 3 {
		t.Errorf("json: %v %d", err, len(items))
	}

	// retry: selected ids reach the WhatsApp service; cross-site posts are refused
	rw := &retryWA{fakeWA: e.wa}
	e.srv.WA = rw
	e.h = e.srv.Handler()
	list, _ := e.st.ListSkipped(ctx, store.SkippedFilter{Reason: store.SkipExpired})
	rec := e.post("/admin/not-downloaded/retry", url.Values{"id": {list[0].ID}})
	if rec.Code != 303 || len(rw.ids) != 1 || rw.ids[0] != list[0].ID {
		t.Errorf("retry: %d ids %v", rec.Code, rw.ids)
	}
	rec = e.do("POST", "/admin/not-downloaded/retry", []byte("id="+list[0].ID), map[string]string{"Origin": "https://evil.example", "Content-Type": "application/x-www-form-urlencoded"})
	if rec.Code != 403 || len(rw.ids) != 1 {
		t.Errorf("cross-site retry: %d", rec.Code)
	}
}
