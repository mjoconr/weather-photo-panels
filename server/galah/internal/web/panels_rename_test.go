package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mjoconr/galah/internal/store"
)

// pairPanel pairs one panel through the API and returns its panel row id and token.
func (e *env) pairPanel(device, board, feed, label string) (string, string) {
	e.t.Helper()
	_, p := e.pairRequest(device, board)
	e.post("/admin/panels/approve", url.Values{"id": {p.RequestID}, "feed": {feed}, "label": {label}})
	_, res := e.pairPoll(p.RequestID, p.PollSecret)
	if res.Token == "" {
		e.t.Fatalf("panel not paired: %+v", res)
	}
	toks, _ := e.st.PanelTokens(e.t.Context())
	for _, tk := range toks {
		if tk.DeviceID == device {
			return tk.ID, res.Token
		}
	}
	e.t.Fatalf("panel row for %s missing", device)
	return "", ""
}

func TestPanelRename(t *testing.T) {
	e := newEnv(t)
	first, _ := e.st.FirstFeed(t.Context())
	id, tok := e.pairPanel("aabbccddeeff", "jc1060p470", first.ID, "Kichen")

	page := e.do("GET", "/admin/panels", nil, nil).Body.String()
	for _, want := range []string{`action="/admin/panels/` + id + `/rename"`, `>Rename</button>`, `value="Kichen"`, "Switch feed", `<label>Feed <select name="feed_id"`} {
		if !strings.Contains(page, want) {
			t.Errorf("panels page lacks %s", want)
		}
	}

	rec := e.post("/admin/panels/"+id+"/rename", url.Values{"label": {"  Kitchen  "}})
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusSeeOther || loc.Path != "/admin/panels" || loc.Query().Get("msg") != "Panel renamed." {
		t.Fatalf("rename: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	toks, _ := e.st.PanelTokens(t.Context())
	if len(toks) != 1 || toks[0].Label != "Kitchen" || toks[0].FeedID != first.ID {
		t.Fatalf("panel after rename: %+v", toks)
	}
	if !strings.Contains(e.do("GET", "/admin/panels?msg=Panel+renamed.", nil, nil).Body.String(), "Kitchen") {
		t.Error("renamed label not shown")
	}
	// the panel's token still works
	if rec := e.do("GET", "/api/v1/photos.json", nil, map[string]string{"Authorization": "Bearer " + tok}); rec.Code != 200 {
		t.Errorf("panel token after rename => %d", rec.Code)
	}

	// empty label refused
	for _, blank := range []string{"", "   "} {
		if msg := flashMsg(e.post("/admin/panels/"+id+"/rename", url.Values{"label": {blank}})); !strings.HasPrefix(msg, "Not renamed") {
			t.Errorf("blank %q: %q", blank, msg)
		}
	}
	if toks, _ := e.st.PanelTokens(t.Context()); toks[0].Label != "Kitchen" {
		t.Errorf("blank rename changed the label: %+v", toks)
	}

	// unknown panel
	if msg := flashMsg(e.post("/admin/panels/nosuchpanel/rename", url.Values{"label": {"Hall"}})); msg != "Not renamed: no such panel." {
		t.Errorf("unknown panel: %q", msg)
	}

	// cross-site POST refused (the admin CSRF check applies to rename too)
	rec = e.do("POST", "/admin/panels/"+id+"/rename", []byte("label=Hall"), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://evil.example.com", "Sec-Fetch-Site": "cross-site"})
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-site rename => %d", rec.Code)
	}
	if toks, _ := e.st.PanelTokens(t.Context()); toks[0].Label != "Kitchen" {
		t.Errorf("cross-site rename changed the label: %+v", toks)
	}
}

func TestOldFramesURLsRedirectToFeeds(t *testing.T) {
	e := newEnv(t)
	first, _ := e.st.FirstFeed(t.Context())
	for from, to := range map[string]string{
		"/admin/frames":                   "/admin/feeds",
		"/admin/frames/" + first.ID:       "/admin/feeds/" + first.ID,
		"/admin/photos?frame=" + first.ID: "",
	} {
		rec := e.do("GET", from, nil, nil)
		if to == "" {
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), `value="`+first.ID+`" selected`) {
				t.Errorf("%s: ?frame= fallback not honoured (%d)", from, rec.Code)
			}
			continue
		}
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != to {
			t.Errorf("%s => %d %s, want 301 %s", from, rec.Code, rec.Header().Get("Location"), to)
		}
	}
	for _, p := range []string{"/admin/feeds", "/admin/feeds/" + first.ID, "/admin/panels"} {
		if rec := e.do("GET", p, nil, nil); rec.Code != 200 {
			t.Errorf("%s => %d", p, rec.Code)
		}
	}
	// the old Panels address (pairing QR codes) still opens the page
	if rec := e.do("GET", "/admin/pair?code=ABCD-EFGH", nil, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Paired panels") {
		t.Errorf("/admin/pair => %d", rec.Code)
	}
	page := e.do("GET", "/admin/feeds", nil, nil).Body.String()
	if strings.Contains(page, "/admin/frames") || strings.Contains(page, ">Frames<") {
		t.Error("feeds page still links to frames")
	}
}

// TestPanelWireNamesUnchanged: deployed firmware reads "frame" in photos.json and
// "frame_id"/"frame_name" in the pairing poll; those names stay, with feed_* alongside.
func TestPanelWireNamesUnchanged(t *testing.T) {
	e := newEnv(t)
	var raw map[string]any
	_ = json.Unmarshal(e.api("/api/v1/photos.json").Body.Bytes(), &raw)
	if _, ok := raw["frame"].(map[string]any); !ok {
		t.Errorf("photos.json lost its \"frame\" object: %v", raw)
	}
	first, _ := e.st.FirstFeed(t.Context())
	_ = e.st.RenameFeed(t.Context(), first.ID, "Family feed")
	_, p := e.pairRequest("aabbccddeeff", "jc1060p470")
	e.post("/admin/panels/approve", url.Values{"id": {p.RequestID}, "feed": {first.ID}, "label": {"Living room"}})
	body, _ := json.Marshal(map[string]string{"request_id": p.RequestID, "poll_secret": p.PollSecret})
	rec := e.do("POST", "/api/v1/pair/poll", body, map[string]string{"Content-Type": "application/json"})
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["status"] != "approved" || got["frame_id"] != first.ID || got["frame_name"] != "Family feed" ||
		got["feed_id"] != first.ID || got["feed_name"] != "Family feed" || got["token"] == "" {
		t.Errorf("approved poll: %s", rec.Body.String())
	}
	var _ = store.Feed{}
}
