package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/mjoconr/galah/internal/photos"
	"github.com/mjoconr/galah/internal/store"
	"github.com/mjoconr/galah/internal/whatsapp"
)

type fakeWA struct {
	status  whatsapp.Status
	qr      []byte
	groups  []whatsapp.Group
	paired  int
	unlinks int
	kicks   int

	accounts []whatsapp.AccountStatus
	enabled  []string
	unlinked []string
}

func (f *fakeWA) Status() whatsapp.Status      { return f.status }
func (f *fakeWA) CurrentQRPNG() ([]byte, bool) { return f.qr, len(f.qr) > 0 }
func (f *fakeWA) StartPairing(context.Context) error {
	f.paired++
	f.status.State = whatsapp.StatePairing
	f.qr = []byte("\x89PNG-fake")
	return nil
}
func (f *fakeWA) Accounts(context.Context) ([]whatsapp.AccountStatus, error) { return f.accounts, nil }
func (f *fakeWA) SetAccountEnabled(_ context.Context, acc string, on bool) error {
	f.enabled = append(f.enabled, acc+":"+strconv.FormatBool(on))
	return nil
}
func (f *fakeWA) Unlink(_ context.Context, acc string) error {
	f.unlinks++
	f.unlinked = append(f.unlinked, acc)
	return nil
}
func (f *fakeWA) KickBackfill() { f.kicks++ }
func (f *fakeWA) ListJoinedGroups(context.Context) ([]whatsapp.Group, error) {
	if f.groups == nil {
		return nil, errors.New("not connected")
	}
	return f.groups, nil
}

type env struct {
	t     *testing.T
	srv   *Server
	h     http.Handler
	st    *store.Store
	in    *photos.Ingestor
	wa    *fakeWA
	token string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.EnsureDefaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	in, err := photos.NewIngestor(st, dir)
	if err != nil {
		t.Fatal(err)
	}
	wa := &fakeWA{status: whatsapp.Status{State: whatsapp.StateUnpaired}}
	srv, err := New(&Server{Store: st, Ingest: in, WA: wa, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	tok, _ := st.DeviceToken(context.Background())
	return &env{t: t, srv: srv, h: srv.Handler(), st: st, in: in, wa: wa, token: tok}
}

func (e *env) do(method, path string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Host = "galah.example.com"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *env) api(path string) *httptest.ResponseRecorder {
	return e.do("GET", path, nil, map[string]string{"Authorization": "Bearer " + e.token})
}

func (e *env) post(path string, form url.Values) *httptest.ResponseRecorder {
	return e.do("POST", path, []byte(form.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://galah.example.com", "Sec-Fetch-Site": "same-origin"})
}

func testJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func (e *env) upload(name string, data []byte, sender, caption string) *httptest.ResponseRecorder {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("sender", sender)
	_ = mw.WriteField("caption", caption)
	fw, _ := mw.CreateFormFile("photo", name)
	_, _ = fw.Write(data)
	mw.Close()
	return e.do("POST", "/admin/upload", buf.Bytes(), map[string]string{
		"Content-Type": mw.FormDataContentType(), "Origin": "https://galah.example.com"})
}

func (e *env) photosJSON() APIResponse {
	e.t.Helper()
	rec := e.api("/api/v1/photos.json")
	if rec.Code != 200 {
		e.t.Fatalf("photos.json: %d %s", rec.Code, rec.Body)
	}
	var r APIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		e.t.Fatal(err)
	}
	return r
}

func TestRootIs404PlainText(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/", "/nope", "/api", "/api/v1/", "/administrator"} {
		rec := e.do("GET", p, nil, nil)
		if rec.Code != 404 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
			t.Errorf("GET %s = %d %q", p, rec.Code, rec.Header().Get("Content-Type"))
		}
		if strings.Contains(strings.ToLower(rec.Body.String()), "galah") {
			t.Errorf("GET %s leaks the app name", p)
		}
	}
}

func TestAPIRequiresBearerToken(t *testing.T) {
	e := newEnv(t)
	cases := map[string]map[string]string{
		"missing":      nil,
		"wrong token":  {"Authorization": "Bearer nope"},
		"wrong scheme": {"Authorization": "Basic " + e.token},
		"raw token":    {"Authorization": e.token},
		"empty bearer": {"Authorization": "Bearer "},
	}
	for name, hdr := range cases {
		for _, p := range []string{"/api/v1/photos.json", "/api/v1/photos/0123456789abcdef.jpg"} {
			rec := e.do("GET", p, nil, hdr)
			if rec.Code != 401 || rec.Header().Get("WWW-Authenticate") == "" {
				t.Errorf("%s %s: %d", name, p, rec.Code)
			}
		}
	}
	if rec := e.api("/api/v1/photos.json"); rec.Code != 200 {
		t.Errorf("valid token: %d", rec.Code)
	}
}

func TestPhotosJSONContractAndHiddenExcluded(t *testing.T) {
	e := newEnv(t)
	if r := e.photosJSON(); r.Schema != 1 || r.Photos == nil || len(r.Photos) != 0 {
		t.Fatalf("empty: %+v", r)
	}
	ctx := context.Background()
	p1, err := e.in.Ingest(ctx, testJPEG(t, 640, 480, color.RGBA{200, 50, 50, 255}), photos.Meta{
		Source: "whatsapp", MsgID: "m1", Sender: "Sarah", Caption: "Hi all", GroupJID: "g@g.us", GroupName: "Family",
		TakenAt: mustTime("2026-12-10T09:00:00Z")})
	if err != nil {
		t.Fatal(err)
	}
	p2, _ := e.in.Ingest(ctx, testJPEG(t, 480, 640, color.RGBA{50, 200, 50, 255}), photos.Meta{
		Source: "whatsapp", MsgID: "m2", Sender: "Tom", GroupJID: "g@g.us", GroupName: "Family", TakenAt: mustTime("2026-12-12T09:00:00Z")})
	p3, _ := e.in.Ingest(ctx, testJPEG(t, 480, 640, color.RGBA{50, 50, 200, 255}), photos.Meta{
		Source: "whatsapp", MsgID: "m3", Sender: "Hidden Hank", TakenAt: mustTime("2026-12-13T09:00:00Z")})
	if err := e.st.SetHidden(ctx, p3.ID, true); err != nil {
		t.Fatal(err)
	}

	rec := e.api("/api/v1/photos.json")
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("content-type %q", ct)
	}
	var raw map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	frame := raw["frame"].(map[string]any)
	for k, want := range map[string]any{"width": 800.0, "height": 1280.0, "slide_seconds": 30.0,
		"night_start": "21:00", "night_end": "06:00", "timezone": "Australia/Adelaide"} {
		if frame[k] != want {
			t.Errorf("frame.%s = %v, want %v", k, frame[k], want)
		}
	}
	r := e.photosJSON()
	if len(r.Photos) != 2 {
		t.Fatalf("want 2 visible photos, got %d: %+v", len(r.Photos), r.Photos)
	}
	if r.Photos[0].ID != p2.ID || r.Photos[1].ID != p1.ID {
		t.Errorf("not newest first: %+v", r.Photos)
	}
	got := r.Photos[1]
	if got.URL != "/api/v1/photos/"+p1.ID+".jpg" || got.Sender != "Sarah" || got.Caption != "Hi all" || got.Group != "Family" ||
		got.TakenAt != "2026-12-10T09:00:00Z" || got.SHA256 != p1.SHA256 || got.Bytes != p1.Bytes || got.Bytes == 0 {
		t.Errorf("photo fields: %+v", got)
	}
	for _, p := range r.Photos {
		if p.ID == p3.ID {
			t.Error("hidden photo leaked into photos.json")
		}
	}
	// conditional GET
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag on photos.json")
	}
	again := e.do("GET", "/api/v1/photos.json", nil, map[string]string{"Authorization": "Bearer " + e.token, "If-None-Match": etag})
	if again.Code != 304 {
		t.Errorf("If-None-Match => %d", again.Code)
	}
	// limit
	if rec := e.api("/api/v1/photos.json?limit=1"); !strings.Contains(rec.Body.String(), p2.ID) || strings.Contains(rec.Body.String(), p1.ID) {
		t.Error("limit=1 should return only the newest")
	}
}

func TestPhotoFileServing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p, err := e.in.Ingest(ctx, testJPEG(t, 1000, 600, color.RGBA{120, 120, 40, 255}), photos.Meta{Source: "upload"})
	if err != nil {
		t.Fatal(err)
	}
	rec := e.api("/api/v1/photos/" + p.ID + ".jpg")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec.Header().Get("ETag") != `"`+p.SHA256+`"` {
		t.Errorf("ETag %q", rec.Header().Get("ETag"))
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=86400" {
		t.Errorf("Cache-Control %q", cc)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(rec.Body.Bytes()))
	if err != nil || cfg.Width != 800 || cfg.Height != 1280 {
		t.Errorf("served image %v %v", cfg, err)
	}
	if rec.Body.Len() != int(p.Bytes) {
		t.Errorf("body %d bytes, row says %d", rec.Body.Len(), p.Bytes)
	}
	cond := e.do("GET", "/api/v1/photos/"+p.ID+".jpg", nil, map[string]string{"Authorization": "Bearer " + e.token, "If-None-Match": rec.Header().Get("ETag")})
	if cond.Code != 304 {
		t.Errorf("conditional => %d", cond.Code)
	}
	for _, bad := range []string{"ffffffffffffffff.jpg", p.ID, p.ID + ".png", "..%2Fgalah.db"} {
		if rec := e.api("/api/v1/photos/" + bad); rec.Code != 404 {
			t.Errorf("%s => %d, want 404", bad, rec.Code)
		}
	}
	// Path-cleaning redirects (../) never serve content.
	if rec := e.api("/api/v1/photos/../galah.db"); rec.Code == 200 || rec.Body.Len() > 200 {
		t.Errorf("traversal => %d", rec.Code)
	}
	_ = e.st.SetHidden(ctx, p.ID, true)
	if rec := e.api("/api/v1/photos/" + p.ID + ".jpg"); rec.Code != 404 {
		t.Errorf("hidden photo served: %d", rec.Code)
	}
}

func TestAdminUploadHideRestoreEndToEnd(t *testing.T) {
	e := newEnv(t)
	rec := e.upload("garden.jpg", testJPEG(t, 1200, 800, color.RGBA{90, 160, 220, 255}), "Aunty Jo", "Garden party")
	if rec.Code != 303 || !strings.HasPrefix(rec.Header().Get("Location"), "/admin") {
		t.Fatalf("upload => %d %s", rec.Code, rec.Header().Get("Location"))
	}
	r := e.photosJSON()
	if len(r.Photos) != 1 || r.Photos[0].Sender != "Aunty Jo" || r.Photos[0].Caption != "Garden party" {
		t.Fatalf("after upload: %+v", r.Photos)
	}
	id := r.Photos[0].ID

	// Gallery shows it with a Hide button, thumbnail is served.
	page := e.do("GET", "/admin/photos", nil, nil)
	if page.Code != 200 || !strings.Contains(page.Body.String(), "/admin/photos/"+id+"/hide") || !strings.Contains(page.Body.String(), "Aunty Jo") {
		t.Fatalf("gallery missing photo: %d", page.Code)
	}
	if th := e.do("GET", "/admin/thumbs/"+id+".jpg", nil, nil); th.Code != 200 || th.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("thumb => %d", th.Code)
	}

	// duplicate upload is reported, not re-added
	if rec := e.upload("again.jpg", testJPEG(t, 1200, 800, color.RGBA{90, 160, 220, 255}), "", ""); rec.Code != 303 || !strings.Contains(rec.Header().Get("Location"), "already") {
		t.Errorf("dup upload location %q", rec.Header().Get("Location"))
	}
	if len(e.photosJSON().Photos) != 1 {
		t.Error("duplicate upload added a photo")
	}

	// Hide
	if rec := e.post("/admin/photos/"+id+"/hide", url.Values{"filter": {"visible"}}); rec.Code != 303 || !strings.HasPrefix(rec.Header().Get("Location"), "/admin") {
		t.Fatalf("hide => %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if n := len(e.photosJSON().Photos); n != 0 {
		t.Fatalf("hidden photo still in API (%d)", n)
	}
	if hp := e.do("GET", "/admin/hidden", nil, nil); !strings.Contains(hp.Body.String(), "/admin/photos/"+id+"/restore") {
		t.Error("hidden view should offer Restore")
	}
	if vp := e.do("GET", "/admin/photos", nil, nil); strings.Contains(vp.Body.String(), id) {
		t.Error("photos view should not list a hidden photo")
	}
	if lp := e.do("GET", "/admin?filter=hidden", nil, nil); lp.Code != 303 || lp.Header().Get("Location") != "/admin/hidden" {
		t.Errorf("legacy ?filter=hidden => %d %q", lp.Code, lp.Header().Get("Location"))
	}
	// Restore
	if rec := e.post("/admin/photos/"+id+"/restore", url.Values{}); rec.Code != 303 {
		t.Fatalf("restore => %d", rec.Code)
	}
	if n := len(e.photosJSON().Photos); n != 1 {
		t.Fatalf("restored photo missing (%d)", n)
	}
	if rec := e.post("/admin/photos/ffffffffffffffff/hide", url.Values{}); rec.Code != 404 {
		t.Errorf("hide unknown => %d", rec.Code)
	}
	// Not an image
	if rec := e.upload("x.jpg", []byte("not an image"), "", ""); rec.Code != 303 || !strings.Contains(rec.Header().Get("Location"), "Problems") {
		t.Errorf("bad upload location %q", rec.Header().Get("Location"))
	}
}

func TestAdminSettingsTokenAndCSRF(t *testing.T) {
	e := newEnv(t)
	// invalid
	rec := e.post("/admin/settings", url.Values{"night_start": {"25:00"}, "night_end": {"06:00"}, "slide_seconds": {"30"}})
	if loc := rec.Header().Get("Location"); rec.Code != 303 || !strings.Contains(loc, "Night") {
		t.Errorf("bad time => %d %s", rec.Code, loc)
	}
	rec = e.post("/admin/settings", url.Values{"night_start": {"22:30"}, "night_end": {"05:45"}, "slide_seconds": {"12"}})
	if rec.Code != 303 {
		t.Fatalf("settings => %d", rec.Code)
	}
	r := e.photosJSON()
	if r.Frame.NightStart != "22:30" || r.Frame.NightEnd != "05:45" || r.Frame.SlideSeconds != 12 {
		t.Errorf("frame after save: %+v", r.Frame)
	}
	if !e.st.SkipForwarded(context.Background()) {
		t.Error("unchecked include-forwarded default should mean new groups skip forwarded")
	}
	e.post("/admin/settings", url.Values{"night_start": {"21:00"}, "night_end": {"06:00"}, "slide_seconds": {"30"}, "include_forwarded_default": {"1"}})
	if e.st.SkipForwarded(context.Background()) {
		t.Error("checked include-forwarded default should mean new groups include forwarded")
	}

	// token shown on page, regenerate invalidates the old one
	first, _ := e.st.FirstFrame(context.Background())
	page := e.do("GET", "/admin/frames/"+first.ID, nil, nil)
	if page.Code != 200 || !strings.Contains(page.Body.String(), e.token) {
		t.Fatalf("admin page missing token (%d)", page.Code)
	}
	old := e.token
	if rec := e.post("/admin/token/regenerate", url.Values{}); rec.Code != 303 {
		t.Fatalf("regen => %d", rec.Code)
	}
	if rec := e.do("GET", "/api/v1/photos.json", nil, map[string]string{"Authorization": "Bearer " + old}); rec.Code != 401 {
		t.Errorf("old token still works: %d", rec.Code)
	}
	nt, _ := e.st.DeviceToken(context.Background())
	e.token = nt
	if rec := e.api("/api/v1/photos.json"); rec.Code != 200 {
		t.Errorf("new token rejected: %d", rec.Code)
	}

	// CSRF: cross-site posts are refused and change nothing
	for name, hdr := range map[string]map[string]string{
		"foreign origin":   {"Origin": "https://evil.example"},
		"null origin":      {"Origin": "null"},
		"cross-site fetch": {"Sec-Fetch-Site": "cross-site"},
	} {
		hdr["Content-Type"] = "application/x-www-form-urlencoded"
		rec := e.do("POST", "/admin/token/regenerate", nil, hdr)
		if rec.Code != 403 {
			t.Errorf("%s => %d, want 403", name, rec.Code)
		}
	}
	if cur, _ := e.st.DeviceToken(context.Background()); cur != nt {
		t.Error("CSRF request changed the token")
	}
}

func TestAdminGroupsAndWhatsAppControls(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.wa.status = whatsapp.Status{State: whatsapp.StateConnected, Paired: true, Connected: true, JID: "61400000000@s.whatsapp.net", PushName: "Alex"}
	e.wa.groups = []whatsapp.Group{{JID: "111@g.us", Name: "Family Photos"}, {JID: "222@g.us", Name: "Netball"}, {JID: "333@g.us", Name: "Sis & Co"}}

	page := e.do("GET", "/admin/groups", nil, nil).Body.String()
	for _, want := range []string{"Family Photos", "Netball", "Sis &amp; Co", `value="111@g.us"`} {
		if !strings.Contains(page, want) {
			t.Errorf("groups page missing %q", want)
		}
	}
	if wp := e.do("GET", "/admin/accounts", nil, nil).Body.String(); !strings.Contains(wp, "Pair new account") {
		t.Error("accounts page should offer Pair new account")
	}
	// Save: tick Family Photos + Sis; also try to sneak in a DM jid.
	rec := e.post("/admin/groups", url.Values{
		"known":   {"111@g.us", "222@g.us", "333@g.us", "61411111111@s.whatsapp.net"},
		"enabled": {"111@g.us", "333@g.us", "61411111111@s.whatsapp.net"},
	})
	if rec.Code != 303 {
		t.Fatalf("groups => %d", rec.Code)
	}
	if !e.st.GroupEnabled(ctx, "111@g.us") || !e.st.GroupEnabled(ctx, "333@g.us") || e.st.GroupEnabled(ctx, "222@g.us") {
		t.Error("group flags wrong")
	}
	if e.st.GroupEnabled(ctx, "61411111111@s.whatsapp.net") {
		t.Error("a DM jid must never be watchable")
	}
	if g, _, _ := e.st.Group(ctx, "111@g.us"); g.Name != "Family Photos" {
		t.Errorf("group name not cached: %q", g.Name)
	}
	page = e.do("GET", "/admin/groups", nil, nil).Body.String()
	if !regexp.MustCompile(`value="111@g.us" checked`).MatchString(page) || regexp.MustCompile(`value="222@g.us" checked`).MatchString(page) {
		t.Error("checkbox state not rendered")
	}

	// unlink
	if rec := e.post("/admin/accounts/unlink", url.Values{"account": {"61400000000@s.whatsapp.net"}}); rec.Code != 303 || e.wa.unlinks != 1 {
		t.Errorf("unlink => %d (%d calls)", rec.Code, e.wa.unlinks)
	}
	// pairing shows an inline QR
	e.wa.status = whatsapp.Status{State: whatsapp.StateUnpaired}
	e.wa.groups = nil
	if rec := e.post("/admin/whatsapp/pair", url.Values{}); rec.Code != 303 || e.wa.paired != 1 {
		t.Fatalf("pair => %d", rec.Code)
	}
	page = e.do("GET", "/admin/accounts", nil, nil).Body.String()
	if !strings.Contains(page, "data:image/png;base64,") || !strings.Contains(page, `http-equiv="refresh"`) {
		t.Error("QR code / auto-refresh missing while pairing")
	}
	// no external resources
	if strings.Contains(page, "http://") || regexp.MustCompile(`(src|href)="https?://`).MatchString(page) {
		t.Error("admin page must not load external resources")
	}
}

func TestAdminWithoutWhatsApp(t *testing.T) {
	e := newEnv(t)
	e.srv.WA = nil
	if rec := e.do("GET", "/admin/accounts", nil, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "disabled") {
		t.Errorf("admin without WA: %d", rec.Code)
	}
	if rec := e.post("/admin/whatsapp/pair", url.Values{}); rec.Code != 303 {
		t.Errorf("pair without WA: %d", rec.Code)
	}
}

func TestMethodAndPathSafety(t *testing.T) {
	e := newEnv(t)
	if rec := e.do("POST", "/api/v1/photos.json", nil, map[string]string{"Authorization": "Bearer " + e.token}); rec.Code == 200 {
		t.Error("POST to API must not succeed")
	}
	for _, p := range []string{"/admin/photos/0123456789abcdef/hide", "/admin/whatsapp/pair", "/admin/token/regenerate"} {
		if rec := e.do("GET", p, nil, nil); rec.Code == 200 {
			t.Errorf("GET on POST-only admin route %s must not succeed", p)
		}
	}
	if rec := e.do("GET", "/admin/thumbs/..%2f..%2fgalah.db", nil, nil); rec.Code != 404 {
		t.Errorf("traversal => %d", rec.Code)
	}
	for _, p := range []string{"/admin/photos", "/admin/whatsapp", "/admin"} {
		if h := e.do("GET", p, nil, nil).Header(); h.Get("Cache-Control") != "no-store" || h.Get("Content-Security-Policy") == "" {
			t.Errorf("%s must send no-store and a CSP", p)
		}
	}
}

func TestAdminOriginChecks(t *testing.T) {
	const form = "application/x-www-form-urlencoded"
	cases := []struct {
		name string
		host string // request Host as the app sees it
		hdr  map[string]string
		want int
	}{
		{"no origin headers", "", map[string]string{}, 303},
		{"same-host https origin, http request behind proxy", "", map[string]string{"Origin": "https://galah.example.com"}, 303},
		{"same-host origin, browser same-origin fetch", "", map[string]string{"Origin": "https://galah.example.com", "Sec-Fetch-Site": "same-origin"}, 303},
		{"same-host origin, case-insensitive", "", map[string]string{"Origin": "https://Galah.Example.Com"}, 303},
		{"same-host origin with forwarded proto", "", map[string]string{"Origin": "https://galah.example.com", "X-Forwarded-Proto": "https", "X-Forwarded-Host": "galah.example.com"}, 303},
		{"proxy rewrote host to loopback, forwarded host matches", "127.0.0.1:8080", map[string]string{"Origin": "https://galah.example.com", "X-Forwarded-Host": "galah.example.com"}, 303},
		{"missing origin, same-host referer", "", map[string]string{"Referer": "https://galah.example.com/admin"}, 303},
		{"null origin with same-origin fetch metadata", "", map[string]string{"Origin": "null", "Sec-Fetch-Site": "same-origin"}, 303},
		{"null origin with same-host referer", "", map[string]string{"Origin": "null", "Referer": "https://galah.example.com/admin"}, 303},

		{"null origin alone", "", map[string]string{"Origin": "null"}, 403},
		{"null origin with cross-site referer", "", map[string]string{"Origin": "null", "Referer": "https://evil.example/"}, 403},
		{"null origin claiming same-origin but cross-site fetch", "", map[string]string{"Origin": "null", "Sec-Fetch-Site": "cross-site"}, 403},
		{"cross-site origin", "", map[string]string{"Origin": "https://evil.example"}, 403},
		{"cross-site origin spoofing forwarded host", "", map[string]string{"Origin": "https://evil.example", "X-Forwarded-Host": "evil.example"}, 403},
		{"cross-site origin on loopback host, spoofed forwarded host mismatch", "127.0.0.1:8080", map[string]string{"Origin": "https://evil.example", "X-Forwarded-Host": "galah.example.com"}, 403},
		{"same host, different port", "", map[string]string{"Origin": "https://galah.example.com:8443"}, 403},
		{"suffix lookalike host", "", map[string]string{"Origin": "https://galah.example.com.evil.example"}, 403},
		{"non-http origin scheme", "", map[string]string{"Origin": "file://galah.example.com"}, 403},
		{"missing origin, cross-site referer", "", map[string]string{"Referer": "https://evil.example/"}, 403},
		{"same-host origin but cross-site fetch", "", map[string]string{"Origin": "https://galah.example.com", "Sec-Fetch-Site": "cross-site"}, 403},
		{"same-site fetch", "", map[string]string{"Sec-Fetch-Site": "same-site"}, 403},
	}
	for _, path := range []string{"/admin/whatsapp/pair", "/admin/groups"} {
		for _, c := range cases {
			e := newEnv(t)
			hdr := map[string]string{"Content-Type": form}
			for k, v := range c.hdr {
				hdr[k] = v
			}
			req := httptest.NewRequest("POST", path, strings.NewReader(""))
			req.Host = "galah.example.com"
			if c.host != "" {
				req.Host = c.host
			}
			for k, v := range hdr {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			e.h.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Errorf("%s %s => %d %q, want %d", path, c.name, rec.Code, strings.TrimSpace(rec.Body.String()), c.want)
			}
			if c.want == 403 && e.wa.paired != 0 {
				t.Errorf("%s %s: refused request still started pairing", path, c.name)
			}
		}
	}
}

func TestReferrerPolicySameOrigin(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/admin", "/healthz"} {
		rec := e.do("GET", path, nil, nil)
		if got := rec.Header().Get("Referrer-Policy"); got != "same-origin" {
			t.Errorf("%s Referrer-Policy = %q, want same-origin", path, got)
		}
	}
	rec := e.do("POST", "/admin/whatsapp/pair", nil, map[string]string{"Origin": "null"})
	if rec.Code != 403 || rec.Header().Get("Referrer-Policy") != "same-origin" {
		t.Errorf("refused POST: %d, Referrer-Policy %q", rec.Code, rec.Header().Get("Referrer-Policy"))
	}
}
