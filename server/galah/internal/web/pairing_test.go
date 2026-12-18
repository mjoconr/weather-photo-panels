package web

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mjoconr/galah/internal/store"
)

func (e *env) pairRequest(device, board string) (int, PairStartResponse) {
	e.t.Helper()
	body, _ := json.Marshal(map[string]string{"device": device, "board": board})
	rec := e.do("POST", "/api/v1/pair/request", body, map[string]string{"Content-Type": "application/json"})
	var p PairStartResponse
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			e.t.Fatal(err)
		}
	}
	return rec.Code, p
}

func (e *env) pairPoll(id, secret string) (int, PairPollResponse) {
	e.t.Helper()
	body, _ := json.Marshal(map[string]string{"request_id": id, "poll_secret": secret})
	rec := e.do("POST", "/api/v1/pair/poll", body, map[string]string{"Content-Type": "application/json"})
	var p PairPollResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &p)
	return rec.Code, p
}

func flash(rec *httptest.ResponseRecorder) string {
	u, _ := url.Parse(rec.Header().Get("Location"))
	return u.Query().Get("msg")
}

func TestPanelPairingPhoneFlow(t *testing.T) {
	e := newEnv(t)
	first, _ := e.st.FirstFeed(t.Context())

	code, p := e.pairRequest("AABBCCDDEEFF", "jc1060p470")
	if code != 200 || p.RequestID == "" || len(p.PollSecret) != 64 || p.ExpiresIn != 600 ||
		p.ApprovePath != "/admin/panels?code="+p.UserCode || p.ApproveURL != "https://galah.example.com"+p.ApprovePath {
		t.Fatalf("request: %d %+v", code, p)
	}
	if c, r := e.pairPoll(p.RequestID, p.PollSecret); c != 200 || r.Status != "pending" || r.Token != "" {
		t.Fatalf("pending poll: %d %+v", c, r)
	}
	if c, _ := e.pairPoll(p.RequestID, "wrong"); c != 404 {
		t.Fatalf("wrong secret: %d", c)
	}

	// the phone lands on the admin page from the QR code (lower case and no dash work too)
	page := e.do("GET", "/admin/panels?code="+strings.ToLower(strings.ReplaceAll(p.UserCode, "-", "")), nil, nil).Body.String()
	for _, want := range []string{p.UserCode, "aabbccddeeff", "7-inch JC1060P470C", `action="/admin/panels/approve"`, `value="` + p.RequestID + `"`} {
		if !strings.Contains(page, want) {
			t.Errorf("pair page lacks %q", want)
		}
	}
	if !strings.Contains(e.do("GET", "/admin/panels?code=ZZZZ-ZZZZ", nil, nil).Body.String(), "No panel is waiting with code ZZZZ-ZZZZ") {
		t.Error("unknown code not explained")
	}
	if !strings.Contains(e.do("GET", "/admin/firmware", nil, nil).Body.String(), `href="/admin/panels"`) {
		t.Error("nav lacks the Panels link")
	}

	// cross-site approve is refused
	rec := e.do("POST", "/admin/pair/approve", []byte(url.Values{"id": {p.RequestID}, "feed": {first.ID}}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://evil.example.net"})
	if rec.Code != 403 {
		t.Fatalf("cross-site approve: %d", rec.Code)
	}
	for _, path := range []string{"/admin/pair/reject", "/admin/pair/revoke", "/admin/pair/delete"} {
		if rec := e.do("POST", path, []byte("id=x"), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://evil.example.net"}); rec.Code != 403 {
			t.Errorf("cross-site %s: %d", path, rec.Code)
		}
	}

	if msg := flash(e.post("/admin/pair/approve", url.Values{"id": {p.RequestID}, "feed": {first.ID}, "label": {"Kitchen panel"}})); !strings.Contains(msg, "Approved") {
		t.Fatalf("approve: %q", msg)
	}
	c, got := e.pairPoll(p.RequestID, p.PollSecret)
	if c != 200 || got.Status != "approved" || len(got.Token) != 64 || got.FeedID != first.ID || got.FeedName != first.Name {
		t.Fatalf("approved poll: %d %+v", c, got)
	}
	if c, again := e.pairPoll(p.RequestID, p.PollSecret); c != 404 || again.Token != "" {
		t.Fatalf("token handed out twice: %d %+v", c, again)
	}

	// the panel token works on the photo and firmware APIs, as does the shared token
	for _, tok := range []string{got.Token, e.token} {
		if rec := e.do("GET", "/api/v1/photos.json", nil, map[string]string{"Authorization": "Bearer " + tok}); rec.Code != 200 {
			t.Errorf("photos with token: %d", rec.Code)
		}
		if c, _ := e.manifest(tok, "jc1060p470", "channel=stable"); c != 204 {
			t.Errorf("firmware with token: %d", c)
		}
	}
	page = e.do("GET", "/admin/panels", nil, nil).Body.String()
	for _, want := range []string{"Kitchen panel", "aabbccddeeff", "Revoke", "active"} {
		if !strings.Contains(page, want) {
			t.Errorf("paired list lacks %q", want)
		}
	}
	if strings.Contains(page, got.Token) {
		t.Fatal("admin page shows the panel token")
	}

	// revoke blocks it at once; the shared token keeps working
	toks, _ := e.st.PanelTokens(t.Context())
	if msg := flash(e.post("/admin/pair/revoke", url.Values{"id": {toks[0].ID}})); !strings.Contains(msg, "Revoked") {
		t.Fatalf("revoke: %q", msg)
	}
	if rec := e.do("GET", "/api/v1/photos.json", nil, map[string]string{"Authorization": "Bearer " + got.Token}); rec.Code != 401 {
		t.Errorf("revoked token on photos: %d", rec.Code)
	}
	if c, _ := e.manifest(got.Token, "jc1060p470", ""); c != 401 {
		t.Errorf("revoked token on firmware: %d", c)
	}
	if rec := e.do("GET", "/api/v1/photos.json", nil, map[string]string{"Authorization": "Bearer " + e.token}); rec.Code != 200 {
		t.Errorf("shared token after revoke: %d", rec.Code)
	}
	if !strings.Contains(e.do("GET", "/admin/panels", nil, nil).Body.String(), "revoked") {
		t.Error("revoked panel not shown")
	}
	if msg := flash(e.post("/admin/pair/delete", url.Values{"id": {toks[0].ID}})); msg != "Removed." {
		t.Errorf("delete: %q", msg)
	}
}

func TestPanelPairingRejectExpireAndInput(t *testing.T) {
	e := newEnv(t)
	first, _ := e.st.FirstFeed(t.Context())
	now := time.Now()
	e.st.SetClock(func() time.Time { return now })

	_, p := e.pairRequest("aabbccddeeff", "jc8012p4a1")
	if msg := flash(e.post("/admin/pair/reject", url.Values{"id": {p.RequestID}})); msg != "Rejected." {
		t.Fatalf("reject: %q", msg)
	}
	if _, r := e.pairPoll(p.RequestID, p.PollSecret); r.Status != "rejected" || r.Token != "" {
		t.Fatalf("rejected poll: %+v", r)
	}
	if msg := flash(e.post("/admin/pair/approve", url.Values{"id": {p.RequestID}, "feed": {first.ID}})); !strings.Contains(msg, "Not approved") {
		t.Errorf("approve after reject: %q", msg)
	}

	_, p = e.pairRequest("aabbccddeeff", "jc1060p470")
	now = now.Add(store.PairTTL + time.Second)
	if msg := flash(e.post("/admin/pair/approve", url.Values{"id": {p.RequestID}, "feed": {first.ID}})); !strings.Contains(msg, "no longer waiting") {
		t.Errorf("approve expired: %q", msg)
	}
	if _, r := e.pairPoll(p.RequestID, p.PollSecret); r.Status != "expired" {
		t.Fatalf("expired poll: %+v", r)
	}

	for _, body := range []string{`{"device":"","board":"jc1060p470"}`, `{"device":"not-hex!","board":"jc1060p470"}`, `{"device":"aabbccddeeff","board":"nosuch"}`, `not json`} {
		if rec := e.do("POST", "/api/v1/pair/request", []byte(body), nil); rec.Code != 400 {
			t.Errorf("request %s: %d", body, rec.Code)
		}
	}
	if rec := e.do("POST", "/api/v1/pair/poll", []byte("{}"), nil); rec.Code != 404 {
		t.Errorf("empty poll: %d", rec.Code)
	}
	big := bytes.Repeat([]byte("a"), 10<<10)
	if rec := e.do("POST", "/api/v1/pair/request", big, nil); rec.Code != 400 {
		t.Errorf("big body: %d", rec.Code)
	}
	for i := 0; i < store.MaxPendingPairs; i++ {
		e.pairRequest("aabbccdd00"+fmtInt(int64(10+i)), "jc1060p470")
	}
	if c, _ := e.pairRequest("ffffffffffff", "jc1060p470"); c != 429 {
		t.Errorf("cap: %d", c)
	}
}
