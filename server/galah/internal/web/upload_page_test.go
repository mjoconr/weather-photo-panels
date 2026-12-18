package web

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

// uploadMulti posts files (name -> bytes) with fields; multi-valued fields repeat.
func (e *env) uploadMulti(files map[string][]byte, fields url.Values, hdr map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, vs := range fields {
		for _, v := range vs {
			_ = mw.WriteField(k, v)
		}
	}
	for name, data := range files {
		fw, _ := mw.CreateFormFile("photo", name)
		_, _ = fw.Write(data)
	}
	mw.Close()
	h := map[string]string{"Content-Type": mw.FormDataContentType(), "Origin": "https://galah.example.com"}
	for k, v := range hdr {
		h[k] = v
	}
	return e.do("POST", "/admin/upload", buf.Bytes(), h)
}

func TestUploadPageRequiresExplicitFeed(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	other, _ := e.st.CreateFeed(ctx, "Other")
	first, _ := e.st.FirstFeed(ctx)

	page := e.do("GET", "/admin/upload", nil, nil).Body.String()
	for _, want := range []string{"id=\"dropzone\"", "upload.js", "name=\"feed_choice\"", "type=\"radio\" name=\"feed\"", ".heic"} {
		if !strings.Contains(page, want) {
			t.Errorf("upload page missing %s", want)
		}
	}
	if strings.Contains(page, " checked") {
		t.Errorf("no feed should be pre-selected when there are several")
	}

	// opened from a feed page: that feed is locked in and shown as a banner
	page = e.do("GET", "/admin/upload?feed="+other.ID, nil, nil).Body.String()
	if !strings.Contains(page, "id=\"dest-locked\"") || !strings.Contains(page, "value=\""+other.ID+"\" data-name=\"Other\" checked") {
		t.Errorf("locked feed page:\n%s", page)
	}
	if feed := e.do("GET", "/admin/feeds/"+other.ID, nil, nil).Body.String(); !strings.Contains(feed, "/admin/upload?feed="+other.ID) {
		t.Errorf("feed page should link to upload for that feed")
	}

	// explicit form with no feed: refused, nothing stored
	jpg := testJPEG(t, 300, 500, colorRed)
	rec := e.uploadMulti(map[string][]byte{"a.jpg": jpg}, url.Values{"feeds_set": {"1"}, "feed_choice": {"1"}}, nil)
	if rec.Code != 303 || !strings.Contains(rec.Header().Get("Location"), "Nothing+was+uploaded") {
		t.Fatalf("no feed => %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if got := apiIDs(t, mustBody(e.apiAs(first.Token, "/api/v1/photos.json"))); len(got) != 0 {
		t.Errorf("refused upload stored a photo: %v", got)
	}
	rec = e.uploadMulti(map[string][]byte{"a.jpg": jpg}, url.Values{"feeds_set": {"1"}, "feed_choice": {"1"}}, map[string]string{"Accept": "application/json"})
	if rec.Code != 400 {
		t.Errorf("no feed JSON => %d", rec.Code)
	}

	// unknown feed id refused
	rec = e.uploadMulti(map[string][]byte{"a.jpg": jpg}, url.Values{"feeds_set": {"1"}, "feed_choice": {"1"}, "feed": {"nope"}}, nil)
	if rec.Code != 303 || !strings.Contains(rec.Header().Get("Location"), "no+longer+exists") {
		t.Errorf("unknown feed => %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// chosen feed plus "also": goes to both, and not to the first feed
	third, _ := e.st.CreateFeed(ctx, "Third")
	rec = e.uploadMulti(map[string][]byte{"a.jpg": jpg}, url.Values{"feeds_set": {"1"}, "feed_choice": {"1"}, "feed": {other.ID}, "also": {third.ID}}, map[string]string{"Accept": "application/json"})
	var res uploadResult
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &res) != nil || res.Added != 1 {
		t.Fatalf("json upload => %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(res.Message, "Other") || !strings.Contains(res.Message, "Third") {
		t.Errorf("message should name the feeds: %q", res.Message)
	}
	if got := apiIDs(t, mustBody(e.apiAs(other.Token, "/api/v1/photos.json"))); len(got) != 1 {
		t.Errorf("other feed: %v", got)
	}
	if got := apiIDs(t, mustBody(e.apiAs(third.Token, "/api/v1/photos.json"))); len(got) != 1 {
		t.Errorf("third feed: %v", got)
	}
	if got := apiIDs(t, mustBody(e.apiAs(first.Token, "/api/v1/photos.json"))); len(got) != 0 {
		t.Errorf("first feed should not show it: %v", got)
	}

	// the same photo again, sent to the first feed: added there, and not removed from Other/Third
	rec = e.uploadMulti(map[string][]byte{"a.jpg": jpg}, url.Values{"feeds_set": {"1"}, "feed_choice": {"1"}, "feed": {first.ID}}, nil)
	loc := rec.Header().Get("Location")
	if rec.Code != 303 || !strings.Contains(loc, "feed="+first.ID) && !strings.Contains(loc, "feed%3D"+first.ID) {
		t.Errorf("redirect should keep the feed: %q", loc)
	}
	for name, tok := range map[string]string{"first": first.Token, "other": other.Token, "third": third.Token} {
		if got := apiIDs(t, mustBody(e.apiAs(tok, "/api/v1/photos.json"))); len(got) != 1 {
			t.Errorf("%s feed after duplicate upload: %v", name, got)
		}
	}
}

func TestUploadHEIC(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	first, _ := e.st.FirstFeed(ctx)
	data, err := os.ReadFile("../photos/testdata/q6.heic")
	if err != nil {
		t.Fatal(err)
	}
	rec := e.uploadMulti(map[string][]byte{"IMG_0001.HEIC": data}, url.Values{"feeds_set": {"1"}, "feed_choice": {"1"}, "feed": {first.ID}}, map[string]string{"Accept": "application/json"})
	var res uploadResult
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &res) != nil || res.Added != 1 || len(res.Errors) != 0 {
		t.Fatalf("heic upload => %d %s", rec.Code, rec.Body)
	}
	ids := apiIDs(t, mustBody(e.apiAs(first.Token, "/api/v1/photos.json")))
	if len(ids) != 1 {
		t.Fatalf("feed photos: %v", ids)
	}
	id := ""
	for k := range ids {
		id = k
	}
	p, err := e.st.Photo(ctx, id)
	if err != nil || p.OrigExt != "heic" {
		t.Errorf("original ext: %+v %v", p, err)
	}
	if img := e.do("GET", "/admin/photos/"+id+".jpg", nil, nil); img.Code != 200 {
		t.Errorf("rendered photo => %d", img.Code)
	}
	if land := e.do("GET", "/api/v1/photos/"+id+".jpg?size=1024x600", nil, map[string]string{"Authorization": "Bearer " + first.Token}); land.Code != 200 {
		t.Errorf("landscape from heic original => %d", land.Code)
	}
}
