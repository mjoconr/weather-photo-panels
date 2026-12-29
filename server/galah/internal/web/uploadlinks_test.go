package web

import (
	"bytes"
	"context"
	"encoding/json"
	"image/color"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/mjoconr/galah/internal/store"
)

var linkURLRe = regexp.MustCompile("/u/([A-Za-z0-9_-]{32})")

type linkRec struct {
	Code     int
	Body     string
	Header   http.Header
	Location string
}

// makeLink creates a link through the admin form and returns its token.
func (e *env) makeLink(feedID string, form url.Values) string {
	e.t.Helper()
	rec := e.post("/admin/feeds/"+feedID+"/links", form)
	if rec.Code != http.StatusSeeOther {
		e.t.Fatalf("create link: %d %s", rec.Code, rec.Body.String())
	}
	page := e.do("GET", "/admin/feeds/"+feedID, nil, nil).Body.String()
	ms := linkURLRe.FindAllStringSubmatch(page, -1)
	if len(ms) == 0 {
		e.t.Fatalf("no link URL on feed page")
	}
	return ms[len(ms)-1][1]
}

func (e *env) linkPost(tokenQuery, field, name string, data []byte, fields url.Values, hdr map[string]string) linkRec {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, vs := range fields {
		for _, v := range vs {
			_ = mw.WriteField(k, v)
		}
	}
	if data != nil {
		fw, _ := mw.CreateFormFile(field, name)
		_, _ = fw.Write(data)
	}
	mw.Close()
	h := map[string]string{"Content-Type": mw.FormDataContentType()}
	for k, v := range hdr {
		h[k] = v
	}
	r := e.do("POST", "/u/"+tokenQuery, buf.Bytes(), h)
	return linkRec{r.Code, r.Body.String(), r.Header(), r.Header().Get("Location")}
}

func decodeLink(t *testing.T, body string) linkResult {
	t.Helper()
	var r linkResult
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("not JSON: %q", body)
	}
	return r
}

func mustFeed(t *testing.T, e *env, id string) store.Feed {
	t.Helper()
	f, ok, err := e.st.Feed(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("feed %s: %v", id, err)
	}
	return f
}

func TestPhoneUploadLinkAdminPage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f, _ := e.st.FirstFeed(ctx)
	page := e.do("GET", "/admin/feeds/"+f.ID, nil, nil).Body.String()
	for _, want := range []string{"Phone upload links", "New phone upload link", `action="/admin/feeds/` + f.ID + `/links"`} {
		if !strings.Contains(page, want) {
			t.Errorf("feed page missing %q", want)
		}
	}
	tok := e.makeLink(f.ID, url.Values{"label": {"Family phone"}, "default_sender": {"Sam"}})
	page = e.do("GET", "/admin/feeds/"+f.ID, nil, nil).Body.String()
	for _, want := range []string{"Family phone", "/u/" + tok, "Copy link", "Rotate", "Revoke", "sender &ldquo;Sam&rdquo;",
		"Add to Home Screen", "Apple Shortcut", "Add Shortcut", "send-photos.shortcut", "View More", "copies the upload link", "Use link from clipboard"} {
		if !strings.Contains(page, want) {
			t.Errorf("feed page missing %q", want)
		}
	}
	links, _ := e.st.UploadLinks(ctx, f.ID)
	id := links[0].ID

	if rec := e.post("/admin/feeds/"+f.ID+"/links/"+id+"/rotate", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("rotate: %d", rec.Code)
	}
	if rec := e.do("GET", "/u/"+tok, nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("old token after rotate: %d", rec.Code)
	}
	links, _ = e.st.UploadLinks(ctx, f.ID)
	nt := links[0].Token
	if rec := e.do("GET", "/u/"+nt, nil, nil); rec.Code != http.StatusOK {
		t.Errorf("new token: %d", rec.Code)
	}
	rec := e.do("POST", "/admin/feeds/"+f.ID+"/links/"+id+"/revoke", nil, map[string]string{"Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-site revoke: %d", rec.Code)
	}
	e.post("/admin/feeds/"+f.ID+"/links/"+id+"/revoke", nil)
	if rec := e.do("GET", "/u/"+nt, nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("revoked token: %d", rec.Code)
	}
	page = e.do("GET", "/admin/feeds/"+f.ID, nil, nil).Body.String()
	if !strings.Contains(page, "revoked") || !strings.Contains(page, "/links/"+id+"/delete") || strings.Contains(page, nt) {
		t.Errorf("revoked link not shown as revoked (or URL still shown)")
	}
	e.post("/admin/feeds/"+f.ID+"/links/"+id+"/delete", nil)
	if links, _ := e.st.UploadLinks(ctx, f.ID); len(links) != 0 {
		t.Errorf("revoked link not deleted: %+v", links)
	}
}

func TestPhoneUploadPageAndHeaders(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f, _ := e.st.FirstFeed(ctx)
	_ = e.st.RenameFeed(ctx, f.ID, "Main feed")
	tok := e.makeLink(f.ID, url.Values{"default_sender": {"Sam"}})
	rec := e.do("GET", "/u/"+tok, nil, nil)
	if rec.Code != 200 {
		t.Fatalf("GET: %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"Add photos to", "Main feed", "Choose photos", `accept="image/*,.heic,.heif" multiple`,
		`name="apple-mobile-web-app-capable" content="yes"`, "apple-mobile-web-app-title", "apple-touch-icon",
		`rel="manifest"`, `value="Sam"`, `enctype="multipart/form-data"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	for _, no := range []string{"/admin/photos", `class="menu"`, f.Token} {
		if strings.Contains(body, no) {
			t.Errorf("page leaks %q", no)
		}
	}
	h := rec.Header()
	if h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("headers: %v", h)
	}
	m := e.do("GET", "/u/m/"+tok, nil, nil)
	if m.Code != 200 || !strings.Contains(m.Body.String(), `"start_url":"/u/`+tok+`"`) || m.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("manifest: %d %s", m.Code, m.Body.String())
	}
	for _, a := range []string{"phone.css", "phone.js", "icon-180.png", "icon-512.png"} {
		if r := e.do("GET", "/u/assets/"+a, nil, nil); r.Code != 200 {
			t.Errorf("asset %s: %d", a, r.Code)
		}
	}

	nf := e.do("GET", "/u/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", nil, nil)
	if nf.Code != 404 || nf.Header().Get("Cache-Control") != "no-store" || nf.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("unknown: %d %v", nf.Code, nf.Header())
	}
	links, _ := e.st.UploadLinks(ctx, f.ID)
	_ = e.st.RevokeUploadLink(ctx, f.ID, links[0].ID)
	rv := e.do("GET", "/u/"+tok, nil, nil)
	if rv.Code != 404 || rv.Body.String() != nf.Body.String() {
		t.Errorf("revoked differs from unknown: %d", rv.Code)
	}
	if r := e.do("GET", "/u/"+tok+"/admin", nil, nil); r.Code != 404 {
		t.Errorf("sub path: %d", r.Code)
	}
	if r := e.do("POST", "/u/"+tok, nil, nil); r.Code != 404 {
		t.Errorf("POST revoked: %d", r.Code)
	}
}

func TestPhoneUploadAddsToItsFeedOnly(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	main, _ := e.st.FirstFeed(ctx)
	other, _ := e.st.CreateFeed(ctx, "Other")
	for _, f := range []store.Feed{main, other} {
		if err := e.st.SetFeedRules(ctx, f.ID, false, true, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	tok := e.makeLink(other.ID, url.Values{"default_sender": {"Sam"}})
	jpg := testJPEG(t, 640, 480, color.RGBA{200, 30, 30, 255})
	jsonH := map[string]string{"Accept": "application/json"}

	r := e.linkPost(tok, "file", "a.jpg", jpg, url.Values{"feed": {main.ID}}, jsonH)
	if r.Code != 200 {
		t.Fatalf("upload: %d %s", r.Code, r.Body)
	}
	res := decodeLink(t, r.Body)
	if !res.OK || res.Added != 1 || res.Feed != "Other" || !strings.Contains(res.Message, "Added 1 photo to Other") {
		t.Errorf("result = %+v", res)
	}
	if r.Header.Get("Referrer-Policy") != "no-referrer" || r.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("headers %v", r.Header)
	}
	photos, _ := e.st.ListFeedPhotos(ctx, mustFeed(t, e, other.ID), 10)
	if len(photos) != 1 {
		t.Fatalf("other feed photos = %d", len(photos))
	}
	if photos[0].Sender != "Sam" {
		t.Errorf("default sender not used: %q", photos[0].Sender)
	}
	if e.st.PhotoInFeed(ctx, mustFeed(t, e, main.ID), photos[0].ID) {
		t.Error("photo leaked onto the other feed")
	}
	links, _ := e.st.UploadLinks(ctx, other.ID)
	if links[0].LastUsedAt.IsZero() {
		t.Error("last_used_at not recorded")
	}

	r = e.linkPost(tok, "photo", "a.jpg", jpg, nil, jsonH)
	if res := decodeLink(t, r.Body); r.Code != 200 || res.Duplicates != 1 {
		t.Errorf("duplicate: %d %+v", r.Code, res)
	}

	heic, err := os.ReadFile("../photos/testdata/q6.heic")
	if err != nil {
		t.Fatal(err)
	}
	r = e.linkPost(tok+"?format=json", "photos", "IMG_0001.HEIC", heic, nil, nil)
	if res := decodeLink(t, r.Body); r.Code != 200 || !res.OK || res.Added != 1 {
		t.Errorf("heic: %d %s", r.Code, r.Body)
	}

	raw := testJPEG(t, 300, 500, color.RGBA{30, 30, 200, 255})
	rr := e.do("POST", "/u/"+tok, raw, map[string]string{"Content-Type": "image/jpeg", "X-Requested-With": "shortcut"})
	if res := decodeLink(t, rr.Body.String()); rr.Code != 200 || res.Added != 1 {
		t.Errorf("raw body: %d %s", rr.Code, rr.Body.String())
	}

	r = e.linkPost(tok, "photo", "b.jpg", testJPEG(t, 320, 240, color.RGBA{30, 200, 30, 255}), url.Values{"sender": {"Alex"}, "caption": {"Beach"}}, nil)
	if r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Location, "/u/"+tok+"?msg=") {
		t.Errorf("form post: %d %s", r.Code, r.Location)
	}
	page := e.do("GET", r.Location, nil, nil).Body.String()
	if !strings.Contains(page, "Added 1 photo to Other") {
		t.Errorf("flash missing")
	}

	r = e.linkPost(tok, "file", "x.txt", []byte("hello, not an image"), nil, jsonH)
	if res := decodeLink(t, r.Body); r.Code != 400 || res.OK {
		t.Errorf("text file: %d %s", r.Code, r.Body)
	}
	big := make([]byte, maxLinkFileBytes+1)
	r = e.linkPost(tok, "file", "big.jpg", big, nil, jsonH)
	if r.Code != http.StatusRequestEntityTooLarge && r.Code != 400 {
		t.Errorf("too large: %d %s", r.Code, r.Body)
	}
	r = e.linkPost("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "file", "a.jpg", jpg, nil, jsonH)
	if r.Code != 404 || decodeLink(t, r.Body).OK {
		t.Errorf("unknown token post: %d %s", r.Code, r.Body)
	}
}

func TestPhoneUploadRateLimit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f, _ := e.st.FirstFeed(ctx)
	tok := e.makeLink(f.ID, nil)
	jpg := testJPEG(t, 64, 64, color.RGBA{9, 9, 9, 255})
	limited := false
	for i := 0; i < 45; i++ {
		r := e.linkPost(tok, "file", "a.jpg", jpg, nil, map[string]string{"Accept": "application/json"})
		if i < 30 && r.Code == http.StatusTooManyRequests {
			t.Fatalf("limited during a batch of 30 (request %d)", i+1)
		}
		if r.Code == http.StatusTooManyRequests {
			limited = true
			if r.Header.Get("Retry-After") == "" {
				t.Error("429 without Retry-After")
			}
			break
		}
	}
	if !limited {
		t.Error("45 uploads in a row were never throttled")
	}

	limited = false
	for i := 0; i < 40; i++ {
		r := e.do("GET", "/u/guessguessguessguessguessgue"+string(rune('a'+i%26)), nil, map[string]string{"X-Forwarded-For": "203.0.113.9"})
		if r.Code == http.StatusTooManyRequests {
			limited = true
			break
		}
		if r.Code != 404 {
			t.Fatalf("guess %d: %d", i, r.Code)
		}
	}
	if !limited {
		t.Error("token guessing was never throttled")
	}
}

func TestPhoneUploadShortcutAsset(t *testing.T) {
	e := newEnv(t)
	r := e.do("GET", "/u/assets/send-photos.shortcut", nil, nil)
	if r.Code != 200 {
		t.Fatalf("shortcut asset: %d", r.Code)
	}
	b := r.Body.Bytes()
	if len(b) < 1000 || string(b[:4]) != "AEA1" {
		t.Errorf("shortcut is not a signed Apple Encrypted Archive (%d bytes)", len(b))
	}
	if ct := r.Header().Get("Content-Type"); ct != "application/x-apple-shortcut" {
		t.Errorf("content type %q", ct)
	}
	if cd := r.Header().Get("Content-Disposition"); !strings.Contains(cd, ".shortcut") {
		t.Errorf("content disposition %q", cd)
	}
}

func TestPhoneUploadPageShortcutAndSender(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f, _ := e.st.FirstFeed(ctx)
	tok := e.makeLink(f.ID, url.Values{"label": {"Label Only"}})
	page := e.do("GET", "/u/"+tok, nil, nil).Body.String()
	for _, want := range []string{"Add Shortcut", "copy-link", "/u/assets/send-photos.shortcut", "View More", "Add to Home Screen",
		`value="Label Only"`, "/u/" + tok} {
		if !strings.Contains(page, want) {
			t.Errorf("phone page missing %q", want)
		}
	}
	js := e.do("GET", "/u/assets/phone.js", nil, nil).Body.String()
	if !strings.Contains(js, "add-shortcut") || !strings.Contains(js, "localStorage") {
		t.Errorf("phone.js missing copy or remember logic")
	}
	_ = ctx
}
