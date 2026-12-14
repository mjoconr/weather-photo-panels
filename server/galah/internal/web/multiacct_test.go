package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mjoconr/galah/internal/store"
	"github.com/mjoconr/galah/internal/whatsapp"
)

const (
	tAccA = "61400000001@s.whatsapp.net"
	tAccB = "61400000002@s.whatsapp.net"
)

func twoAccounts(e *env) {
	now := time.Now()
	e.wa.accounts = []whatsapp.AccountStatus{
		{Account: store.Account{JID: tAccA, DeviceJID: "61400000001:14@s.whatsapp.net", Phone: "61400000001", Label: "Home", Enabled: true, Status: store.AccountConnected, LastConnectedAt: now}, State: "connected"},
		{Account: store.Account{JID: tAccB, DeviceJID: "61400000002:5@s.whatsapp.net", Phone: "61400000002", Label: "Second", Enabled: true, Status: store.AccountLoggedOut}, State: "logged_out",
			Warning: "Logged out by WhatsApp. Pair this account again."},
	}
	e.wa.status = whatsapp.Status{State: whatsapp.StateConnected, Paired: true, Connected: true}
	e.wa.groups = []whatsapp.Group{
		{Account: tAccA, JID: "111@g.us", Name: "Family Photos"},
		{Account: tAccB, JID: "111@g.us", Name: "Family Photos"},
		{Account: tAccB, JID: "222@g.us", Name: "Netball"},
	}
}

func TestAccountsPageListsAndActs(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	twoAccounts(e)
	for _, a := range e.wa.accounts {
		_, _ = e.st.SaveAccountDevice(ctx, a.JID, a.DeviceJID, a.Phone, "", a.Label)
	}
	page := e.do("GET", "/admin/accounts", nil, nil).Body.String()
	for _, want := range []string{"Home", "Second", "logged_out", "Logged out by WhatsApp", "Pair new account", "Last connected", "/admin/accounts/rename", "/admin/accounts/unlink"} {
		if !strings.Contains(page, want) {
			t.Errorf("accounts page missing %q", want)
		}
	}
	if rec := e.do("GET", "/admin/whatsapp", nil, nil); rec.Code != 303 || rec.Header().Get("Location") != "/admin/accounts" {
		t.Errorf("old whatsapp page: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := e.post("/admin/accounts/rename", url.Values{"account": {tAccA}, "label": {"Kitchen"}}); rec.Code != 303 {
		t.Fatalf("rename %d", rec.Code)
	}
	if a, _, _ := e.st.AccountByJID(ctx, tAccA); a.Label != "Kitchen" {
		t.Errorf("label %q", a.Label)
	}
	if rec := e.post("/admin/accounts/enable", url.Values{"account": {tAccB}, "enabled": {"0"}}); rec.Code != 303 || len(e.wa.enabled) != 1 || e.wa.enabled[0] != tAccB+":false" {
		t.Errorf("disable %d %v", rec.Code, e.wa.enabled)
	}
	if rec := e.post("/admin/accounts/unlink", url.Values{"account": {tAccA}}); rec.Code != 303 || len(e.wa.unlinked) != 1 || e.wa.unlinked[0] != tAccA {
		t.Errorf("unlink %d %v", rec.Code, e.wa.unlinked)
	}
	if rec := e.post("/admin/whatsapp/pair", url.Values{}); rec.Code != 303 || e.wa.paired != 1 || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/accounts") {
		t.Errorf("pair %d %s", rec.Code, rec.Header().Get("Location"))
	}
}

func TestGroupsPagePerAccount(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	twoAccounts(e)
	page := e.do("GET", "/admin/groups", nil, nil).Body.String()
	for _, want := range []string{`value="` + tAccA + `|111@g.us"`, `value="` + tAccB + `|111@g.us"`, "Home", "Second", "All accounts"} {
		if !strings.Contains(page, want) {
			t.Errorf("groups page missing %q", want)
		}
	}
	page = e.do("GET", "/admin/groups?account="+url.QueryEscape(tAccB), nil, nil).Body.String()
	if strings.Contains(page, `name="enabled" value="`+tAccA+`|`) || !strings.Contains(page, tAccB+"|222@g.us") {
		t.Error("account filter should show only B's rows")
	}

	// tick 111 for A only, keep forwarded for B's 111 only
	rec := e.post("/admin/groups", url.Values{
		"known":             {tAccA + "|111@g.us", tAccB + "|111@g.us", tAccB + "|222@g.us"},
		"enabled":           {tAccA + "|111@g.us", tAccB + "|222@g.us"},
		"include_forwarded": {tAccB + "|111@g.us"},
		"fwd_form":          {"1"},
	})
	if rec.Code != 303 {
		t.Fatalf("save %d", rec.Code)
	}
	if !e.st.GroupEnabledFor(ctx, tAccA, "111@g.us") || e.st.GroupEnabledFor(ctx, tAccB, "111@g.us") || !e.st.GroupEnabledFor(ctx, tAccB, "222@g.us") {
		t.Error("ticks not saved per account")
	}
	if e.st.IncludeForwardedFor(ctx, tAccA, "111@g.us") || !e.st.IncludeForwardedFor(ctx, tAccB, "111@g.us") {
		t.Error("forwarded flag not saved per account")
	}
	page = e.do("GET", "/admin/groups", nil, nil).Body.String()
	if !strings.Contains(page, `name="enabled" value="`+tAccA+`|111@g.us" checked`) {
		t.Error("A's tick not shown")
	}
}

func healthReq(e *env, remote string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/healthz", nil)
	req.RemoteAddr = remote
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func TestHealthzAccess(t *testing.T) {
	e := newEnv(t)
	if rec := healthReq(e, "127.0.0.1:40000", nil); rec.Code != 200 {
		t.Errorf("loopback without token: %d", rec.Code)
	}
	if rec := healthReq(e, "[::1]:40000", nil); rec.Code != 200 {
		t.Errorf("ipv6 loopback: %d", rec.Code)
	}
	if rec := healthReq(e, "127.0.0.1:40000", map[string]string{"X-Forwarded-For": "203.0.113.9"}); rec.Code != 401 {
		t.Errorf("proxied request must not count as local: %d", rec.Code)
	}
	if rec := healthReq(e, "203.0.113.9:40000", nil); rec.Code != 401 {
		t.Errorf("remote without token, none configured: %d", rec.Code)
	}
	e.srv.HealthToken = "test-health-token"
	if rec := healthReq(e, "203.0.113.9:40000", nil); rec.Code != 401 {
		t.Errorf("remote without token: %d", rec.Code)
	}
	if rec := healthReq(e, "203.0.113.9:40000", map[string]string{"Authorization": "Bearer wrong"}); rec.Code != 401 {
		t.Errorf("remote wrong token: %d", rec.Code)
	}
	if rec := healthReq(e, "203.0.113.9:40000", map[string]string{"Authorization": "Bearer test-health-token"}); rec.Code != 200 {
		t.Errorf("remote right token: %d", rec.Code)
	}
	if rec := healthReq(e, "127.0.0.1:40000", nil); rec.Code != 200 {
		t.Errorf("loopback still fine with a token set: %d", rec.Code)
	}
	if rec := e.do("GET", "/livez", nil, nil); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"ok":true}` {
		t.Errorf("livez %d %s", rec.Code, rec.Body)
	}
	_ = http.StatusOK
}

func TestHealthzReport(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	twoAccounts(e)
	e.srv.Version = "v-test"
	e.srv.Started = time.Now().Add(-90 * time.Second)
	e.srv.DataDir = t.TempDir()
	_ = e.st.RecordSkipped(ctx, store.Skipped{ChatJID: "111@g.us", MsgID: "f1", MediaType: store.MediaImage, Reason: store.SkipExpired})
	_ = e.st.RecordSkipped(ctx, store.Skipped{ChatJID: "111@g.us", MsgID: "f2", MediaType: store.MediaImage, Reason: store.SkipForwarded})

	rec := healthReq(e, "127.0.0.1:1", nil)
	var rep struct {
		OK       bool   `json:"ok"`
		Version  string `json:"version"`
		Uptime   int64  `json:"uptime_seconds"`
		Accounts []struct {
			Label   string  `json:"label"`
			Status  string  `json:"status"`
			Last    *string `json:"last_connected_at"`
			Warning bool    `json:"warning"`
		} `json:"accounts"`
		LastIngest *string `json:"last_ingest_at"`
		Failed     int     `json:"failed_downloads_24h"`
		DiskFree   *uint64 `json:"disk_free_bytes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err, rec.Body.String())
	}
	if rep.OK || rep.Version != "v-test" || rep.Uptime < 89 || rep.Uptime > 120 {
		t.Errorf("report %+v", rep)
	}
	if len(rep.Accounts) != 2 || rep.Accounts[0].Label != "Home" || rep.Accounts[0].Warning || rep.Accounts[0].Last == nil ||
		rep.Accounts[1].Status != "logged_out" || !rep.Accounts[1].Warning {
		t.Errorf("accounts %+v", rep.Accounts)
	}
	if rep.LastIngest != nil || rep.Failed != 1 || rep.DiskFree == nil || *rep.DiskFree == 0 {
		t.Errorf("ingest %v failed %d disk %v", rep.LastIngest, rep.Failed, rep.DiskFree)
	}
	if strings.Contains(rec.Body.String(), tAccA) {
		t.Error("health report should not list phone numbers / JIDs")
	}
}
