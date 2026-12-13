package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mjoconr/galah/internal/store"
	"github.com/mjoconr/galah/internal/whatsapp"
)

// seed inserts n visible photos, newest = highest index, straight into the store.
func seed(t *testing.T, e *env, n int) []string {
	t.Helper()
	base := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	var ids []string
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%016x", 0xa000+i)
		err := e.st.InsertPhoto(context.Background(), store.Photo{
			ID: id, MsgID: fmt.Sprint("m", i), OrigSHA256: fmt.Sprint("o", i), SHA256: "r", Source: "whatsapp",
			Sender: fmt.Sprint("Sender", i), GroupJID: "g@g.us", GroupName: "Family", TakenAt: base.Add(time.Duration(i) * time.Minute),
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

var jsonHdr = map[string]string{
	"Accept": "application/json", "Content-Type": "application/x-www-form-urlencoded",
	"Origin": "https://galah.example.com", "Sec-Fetch-Site": "same-origin",
}

func TestAdminIndexRedirectsToPhotos(t *testing.T) {
	e := newEnv(t)
	for path, want := range map[string]string{"/admin": "/admin/photos", "/admin/": "/admin/photos"} {
		rec := e.do("GET", path, nil, nil)
		if rec.Code != 303 || rec.Header().Get("Location") != want {
			t.Errorf("%s => %d %q", path, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := e.do("GET", "/admin?msg=hello+there", nil, nil); rec.Header().Get("Location") != "/admin/photos?msg=hello+there" {
		t.Errorf("flash message lost: %q", rec.Header().Get("Location"))
	}
}

func TestEveryViewHasSidebarAndNoInlineCode(t *testing.T) {
	e := newEnv(t)
	seed(t, e, 2)
	e.wa.status = whatsapp.Status{State: whatsapp.StateConnected, Paired: true, Connected: true}
	views := map[string]string{"/admin/photos": "photos", "/admin/hidden": "hidden", "/admin/whatsapp": "whatsapp",
		"/admin/groups": "groups", "/admin/upload": "upload", "/admin/settings": "settings", "/admin/frames": "frames", "/admin/duplicates": "duplicates"}
	for path, key := range views {
		rec := e.do("GET", path, nil, nil)
		if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s => %d", path, rec.Code)
			continue
		}
		page := rec.Body.String()
		for _, link := range []string{"/admin/photos", "/admin/hidden", "/admin/whatsapp", "/admin/groups", "/admin/upload", "/admin/settings"} {
			if !strings.Contains(page, `href="`+link+`"`) {
				t.Errorf("%s: sidebar link %s missing", path, link)
			}
		}
		active := regexp.MustCompile(`<a href="([^"]+)" class="on" aria-current="page"`).FindAllStringSubmatch(page, -1)
		if len(active) != 1 || active[0][1] != "/admin/"+key {
			t.Errorf("%s: active item %v, want /admin/%s", path, active, key)
		}
		if !strings.Contains(page, "<h1>Admin</h1>") {
			t.Errorf("%s: missing H1", path)
		}
		// CSP is script-src 'self' / style-src 'self': inline code or styles would be blocked
		for _, bad := range []string{"<style", "onclick=", "onsubmit=", "onload=", " style=", "javascript:"} {
			if strings.Contains(page, bad) {
				t.Errorf("%s contains inline %q", path, bad)
			}
		}
		if regexp.MustCompile(`<script(\s[^>]*)?>[^<]`).MatchString(page) {
			t.Errorf("%s has an inline script", path)
		}
		if regexp.MustCompile(`(src|href)="https?://`).MatchString(page) {
			t.Errorf("%s loads an external resource", path)
		}
	}
	csp := e.do("GET", "/admin/photos", nil, nil).Header().Get("Content-Security-Policy")
	for _, want := range []string{"script-src 'self'", "style-src 'self'", "connect-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %s", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") {
		t.Errorf("CSP still allows inline code: %s", csp)
	}
}

func TestPhotosViewIsTheLandingGridWithCards(t *testing.T) {
	e := newEnv(t)
	ids := seed(t, e, 3)
	page := e.do("GET", "/admin/photos", nil, nil).Body.String()
	if strings.Contains(page, e.token) {
		t.Error("device token belongs on the settings view, not above the photos")
	}
	if i, j := strings.Index(page, `id="grid"`), strings.Index(page, "<article"); i < 0 || j < i {
		t.Error("the grid must come first")
	}
	// newest first; each card carries date, sender, group, a fixed-size lazy thumbnail and a hide form
	if strings.Index(page, ids[2]) > strings.Index(page, ids[0]) {
		t.Error("newest photo should come first")
	}
	for _, want := range []string{"Sender2", "Family", "1 Jun 2026", `loading="lazy"`, `width="240" height="384"`,
		"/admin/thumbs/" + ids[2] + ".jpg", "/admin/photos/" + ids[2] + ".jpg", "/admin/photos/" + ids[2] + "/hide", "<dialog", `data-count="visible">3<`} {
		if !strings.Contains(page, want) {
			t.Errorf("photos view missing %q", want)
		}
	}
	// the no-JS fallback carries the neighbour to land on after the redirect
	if !strings.Contains(page, `name="next" value="`+ids[1]+`"`) {
		t.Error("hide form should carry the next card id")
	}
}

func TestHideRestoreViaFetchAndNoJSFallback(t *testing.T) {
	e := newEnv(t)
	ids := seed(t, e, 4)
	// fetch variant: 200 + JSON with fresh counts
	rec := e.do("POST", "/admin/photos/"+ids[2]+"/hide", []byte("view=photos&next="+ids[1]), jsonHdr)
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("fetch hide => %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var res actionResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || !res.OK || res.ID != ids[2] || !res.Hidden || res.Counts.Visible != 3 || res.Counts.Hidden != 1 {
		t.Errorf("hide json: %+v %v (%s)", res, err, rec.Body)
	}
	if ph, _ := e.st.Photo(context.Background(), ids[2]); !ph.Hidden {
		t.Error("photo not hidden")
	}
	rec = e.do("POST", "/admin/photos/"+ids[2]+"/restore", nil, jsonHdr)
	res = actionResult{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); rec.Code != 200 || err != nil || res.Hidden || res.Counts.Visible != 4 || res.Counts.Hidden != 0 {
		t.Errorf("restore => %d %+v", rec.Code, res)
	}
	// unknown photo: JSON 404 for fetch, plain 404 otherwise
	rec = e.do("POST", "/admin/photos/ffffffffffffffff/hide", nil, jsonHdr)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), `"ok":false`) && !strings.Contains(rec.Body.String(), `"error"`) {
		t.Errorf("unknown via fetch => %d %s", rec.Code, rec.Body)
	}

	// no-JS form post: redirected back to the same view, anchored at the next card
	form := map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://galah.example.com"}
	rec = e.do("POST", "/admin/photos/"+ids[3]+"/hide", []byte("view=photos&next="+ids[2]), form)
	if rec.Code != 303 || rec.Header().Get("Location") != "/admin/photos#p-"+ids[2] {
		t.Errorf("no-JS hide => %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = e.do("POST", "/admin/photos/"+ids[3]+"/restore", []byte("view=hidden&next=nonsense"), form)
	if rec.Code != 303 || rec.Header().Get("Location") != "/admin/hidden#grid" {
		t.Errorf("no-JS restore => %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestFetchHideIsRefusedCrossSite(t *testing.T) {
	e := newEnv(t)
	ids := seed(t, e, 1)
	cases := map[string]map[string]string{
		"foreign origin":     {"Origin": "https://evil.example"},
		"cross-site fetch":   {"Sec-Fetch-Site": "cross-site", "Origin": "https://galah.example.com"},
		"same-site (subdom)": {"Sec-Fetch-Site": "same-site"},
		"null origin alone":  {"Origin": "null"},
	}
	for name, extra := range cases {
		hdr := map[string]string{"Accept": "application/json", "Content-Type": "application/x-www-form-urlencoded"}
		for k, v := range extra {
			hdr[k] = v
		}
		for _, action := range []string{"hide", "restore"} {
			if rec := e.do("POST", "/admin/photos/"+ids[0]+"/"+action, nil, hdr); rec.Code != 403 {
				t.Errorf("%s %s => %d, want 403", name, action, rec.Code)
			}
		}
	}
	if ph, _ := e.st.Photo(context.Background(), ids[0]); ph.Hidden {
		t.Error("a refused request changed the photo")
	}
	// a same-origin fetch from the browser (Origin + Sec-Fetch-Site) passes
	if rec := e.do("POST", "/admin/photos/"+ids[0]+"/hide", nil, jsonHdr); rec.Code != 200 {
		t.Errorf("same-origin fetch => %d", rec.Code)
	}
}

func TestPhotosPaginationLoadMore(t *testing.T) {
	e := newEnv(t)
	n := photosPageSize + 20
	ids := seed(t, e, n)
	cards := func(s string) []string { return regexp.MustCompile(`id="p-([0-9a-f]{16})"`).FindAllString(s, -1) }
	page := e.do("GET", "/admin/photos", nil, nil).Body.String()
	if got := len(cards(page)); got != photosPageSize {
		t.Fatalf("first page has %d cards, want %d", got, photosPageSize)
	}
	m := regexp.MustCompile(`<a class="more" data-more href="([^"]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("no Load more link")
	}
	// hiding a card that is already on screen must not shift what the next page contains
	if rec := e.do("POST", "/admin/photos/"+ids[n-1]+"/hide", nil, jsonHdr); rec.Code != 200 {
		t.Fatalf("hide %d", rec.Code)
	}
	more := strings.ReplaceAll(m[1], "&amp;", "&")
	frag := e.do("GET", more+"&fragment=1", nil, nil)
	if frag.Code != 200 {
		t.Fatalf("fragment => %d", frag.Code)
	}
	body := frag.Body.String()
	if strings.Contains(body, "<html") || strings.Contains(body, "<aside") {
		t.Error("fragment must be bare cards, not a whole page")
	}
	if got := len(cards(body)); got != 20 {
		t.Errorf("fragment has %d cards, want 20 (no repeats, none skipped)", got)
	}
	if strings.Contains(body, "data-more") {
		t.Error("last page must not offer Load more")
	}
	// the no-JS version of the same link is a full page of older photos with a way back
	full := e.do("GET", more, nil, nil).Body.String()
	if !strings.Contains(full, "Back to the newest") || len(cards(full)) != 20 {
		t.Error("no-JS older page broken")
	}
	// garbage cursor falls back to the newest page
	if rec := e.do("GET", "/admin/photos?after=nope", nil, nil); rec.Code != 200 || len(cards(rec.Body.String())) != photosPageSize {
		t.Errorf("bad cursor => %d", rec.Code)
	}
}

func TestStaticAssets(t *testing.T) {
	e := newEnv(t)
	page := e.do("GET", "/admin/photos", nil, nil).Body.String()
	m := regexp.MustCompile(`/admin/static/admin\.css\?v=([0-9a-f]+)`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("stylesheet link missing")
	}
	ver := m[1]
	css := e.do("GET", "/admin/static/admin.css?v="+ver, nil, nil)
	if css.Code != 200 || !strings.HasPrefix(css.Header().Get("Content-Type"), "text/css") || !strings.Contains(css.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("css => %d %q %q", css.Code, css.Header().Get("Content-Type"), css.Header().Get("Cache-Control"))
	}
	if !strings.Contains(css.Body.String(), "#256b3c") || !strings.Contains(css.Body.String(), "aspect-ratio") {
		t.Error("css lacks the green sidebar / aspect-ratio boxes")
	}
	js := e.do("GET", "/admin/static/admin.js?v="+ver, nil, nil)
	if js.Code != 200 || !strings.HasPrefix(js.Header().Get("Content-Type"), "text/javascript") || !strings.Contains(js.Body.String(), "showModal") {
		t.Errorf("js => %d %q", js.Code, js.Header().Get("Content-Type"))
	}
	if rec := e.do("GET", "/admin/static/admin.css", nil, nil); strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Error("an unversioned asset URL must not be cached forever")
	}
	for _, p := range []string{"/admin/static/nope.css", "/admin/static/..%2fserver.go", "/admin/static/admin.html"} {
		if rec := e.do("GET", p, nil, nil); rec.Code != 404 {
			t.Errorf("%s => %d", p, rec.Code)
		}
	}
}

func TestActionsRedirectToTheirOwnView(t *testing.T) {
	e := newEnv(t)
	form := map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://galah.example.com"}
	for path, want := range map[string]string{
		"/admin/whatsapp/pair": "/admin/whatsapp", "/admin/whatsapp/unlink": "/admin/whatsapp", "/admin/groups": "/admin/groups",
		"/admin/token/regenerate": "/admin/frames", "/admin/settings": "/admin/settings",
	} {
		rec := e.do("POST", path, []byte(url.Values{"night_start": {"99"}}.Encode()), form)
		if rec.Code != 303 || !strings.HasPrefix(rec.Header().Get("Location"), want) {
			t.Errorf("%s => %d %q, want %s", path, rec.Code, rec.Header().Get("Location"), want)
		}
	}
}
