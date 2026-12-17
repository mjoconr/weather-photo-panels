package web

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/url"
	"strings"
	"testing"

	"github.com/mjoconr/galah/internal/photos"
	"github.com/mjoconr/galah/internal/store"
)

func TestUploadWithWeatherTagsGoesToWeatherLibrary(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	page := e.do("GET", "/admin/upload", nil, nil).Body.String()
	for _, want := range []string{`name="condition"`, `(none &mdash; family photo)`, `value="partlycloudy"`, `name="daypart"`, `value="golden"`} {
		if !strings.Contains(page, want) {
			t.Errorf("upload page missing %q", want)
		}
	}
	rec := e.uploadTo(testJPEG(t, 1200, 700, colorRed), map[string]string{"condition": "rain", "daypart": "dusk", "sender": "Tester"})
	if rec.Code != 303 || !strings.Contains(rec.Header().Get("Location"), "Weather+tags+set") {
		t.Fatalf("tagged upload => %d %q", rec.Code, rec.Header().Get("Location"))
	}
	list, err := e.st.ListPhotos(ctx, store.FilterAll, 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("photos: %d %v", len(list), err)
	}
	id := list[0].ID
	if c, d, _ := e.st.PhotoTags(ctx, id); c != "rain" || d != "dusk" {
		t.Errorf("stored tags %q %q", c, d)
	}
	if body := e.do("GET", "/admin/weather", nil, nil).Body.String(); !strings.Contains(body, id) || !strings.Contains(body, `action="/admin/weather/tags"`) {
		t.Errorf("tagged upload not on weather page with tag form")
	}
	if body := e.do("GET", "/admin/photos", nil, nil).Body.String(); strings.Contains(body, id) {
		t.Errorf("tagged upload shown on family Photos page")
	}
	// unknown values are refused
	rec = e.uploadTo(testJPEG(t, 900, 600, color.RGBA{1, 2, 3, 255}), map[string]string{"condition": "hail"})
	if !strings.Contains(rec.Header().Get("Location"), "Choose+a+weather") {
		t.Errorf("unknown condition not refused: %q", rec.Header().Get("Location"))
	}
	if list, _ = e.st.ListPhotos(ctx, store.FilterAll, 0); len(list) != 1 {
		t.Errorf("refused upload stored: %d photos", len(list))
	}
}

func TestWeatherRetag(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p, err := e.in.Ingest(ctx, testJPEG(t, 1200, 700, colorRed), photos.Meta{Source: "upload"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetPhotoTags(ctx, p.ID, "rain", "dusk"); err != nil {
		t.Fatal(err)
	}
	rec := e.post("/admin/weather/tags", url.Values{"id": {p.ID}, "condition": {"storm"}, "daypart": {"night"}})
	if rec.Code != 303 || !strings.Contains(rec.Header().Get("Location"), "Tags+saved") {
		t.Fatalf("retag => %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if c, d, _ := e.st.PhotoTags(ctx, p.ID); c != "storm" || d != "night" {
		t.Errorf("after retag %q %q", c, d)
	}
	// preselected on the card
	body := e.do("GET", "/admin/weather", nil, nil).Body.String()
	if !strings.Contains(body, `value="storm" selected`) || !strings.Contains(body, `value="night" selected`) {
		t.Errorf("card dropdowns not preselected")
	}
	// frame filter kept on redirect
	f, _ := e.st.FirstFrame(ctx)
	rec = e.post("/admin/weather/tags", url.Values{"id": {p.ID}, "frame": {f.ID}, "condition": {"fog"}, "daypart": {""}})
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/admin/weather?frame="+f.ID) {
		t.Errorf("redirect lost frame: %q", loc)
	}
	// invalid value rejected, tags unchanged
	rec = e.post("/admin/weather/tags", url.Values{"id": {p.ID}, "condition": {"hail"}, "daypart": {"night"}})
	if !strings.Contains(rec.Header().Get("Location"), "Choose+a+weather") {
		t.Errorf("invalid value not refused: %q", rec.Header().Get("Location"))
	}
	if c, _, _ := e.st.PhotoTags(ctx, p.ID); c != "fog" {
		t.Errorf("invalid retag changed tags to %q", c)
	}
	// unknown photo
	rec = e.post("/admin/weather/tags", url.Values{"id": {"nope"}, "condition": {"rain"}})
	if !strings.Contains(rec.Header().Get("Location"), "No+such+photo") {
		t.Errorf("bad id: %q", rec.Header().Get("Location"))
	}
	// cross-site refused
	rec = e.do("POST", "/admin/weather/tags", []byte(url.Values{"id": {p.ID}, "condition": {"rain"}}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://evil.example.net"})
	if rec.Code != 403 {
		t.Errorf("cross-site retag => %d", rec.Code)
	}
	rec = e.do("POST", "/admin/weather/tags", []byte(url.Values{"id": {p.ID}, "condition": {"rain"}}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Sec-Fetch-Site": "cross-site"})
	if rec.Code != 403 {
		t.Errorf("cross-site (Sec-Fetch-Site) retag => %d", rec.Code)
	}
	if c, _, _ := e.st.PhotoTags(ctx, p.ID); c != "fog" {
		t.Errorf("cross-site retag changed tags to %q", c)
	}
	// clearing both returns it to the family photos
	rec = e.post("/admin/weather/tags", url.Values{"id": {p.ID}, "condition": {""}, "daypart": {""}})
	if !strings.Contains(rec.Header().Get("Location"), "Tags+cleared") {
		t.Errorf("clear: %q", rec.Header().Get("Location"))
	}
	if c, d, _ := e.st.PhotoTags(ctx, p.ID); c != "" || d != "" {
		t.Errorf("tags not cleared: %q %q", c, d)
	}
	if body := e.do("GET", "/admin/photos", nil, nil).Body.String(); !strings.Contains(body, p.ID) {
		t.Errorf("cleared photo not back on family Photos page")
	}
}

func TestFramesShowWeatherPhotoCount(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f, _ := e.st.FirstFrame(ctx)
	for i, c := range []color.RGBA{{10, 20, 30, 255}, {40, 50, 60, 255}, {70, 80, 90, 255}} {
		p, err := e.in.Ingest(ctx, patternJPEG(t, 1200, 700, c), photos.Meta{Source: "upload"})
		if err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			if err := e.st.SetPhotoTags(ctx, p.ID, "clear", "midday"); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, path := range []string{"/admin/frames", "/admin/frames/" + f.ID} {
		body := e.do("GET", path, nil, nil).Body.String()
		if !strings.Contains(body, "2 weather photos") || !strings.Contains(body, "/admin/weather?frame="+f.ID) {
			t.Errorf("%s missing weather count/link:\n%s", path, body)
		}
	}
	if body := e.do("GET", "/admin/weather?frame="+f.ID, nil, nil).Body.String(); strings.Count(body, `action="/admin/weather/tags"`) != 2 {
		t.Errorf("frame weather view should show 2 tag forms")
	}
}

func patternJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
			if (x*7+y*13)%(int(c.R)+3) < 2 {
				img.Set(x, y, color.RGBA{c.B, c.R, 255, 255})
			}
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestPhotosJSONNormalisesCurlyPunctuation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, err := e.in.Ingest(ctx, testJPEG(t, 1200, 700, colorRed), photos.Meta{Source: "upload",
		Caption: "The O\u2019Connor Oracle\u2026", Sender: "\u201cSam\u201d", GroupName: "\u2018Family\u2019"})
	if err != nil {
		t.Fatal(err)
	}
	rec := e.api("/api/v1/photos.json")
	var raw struct {
		Photos []map[string]any `json:"photos"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil || len(raw.Photos) != 1 {
		t.Fatalf("photos.json: %v %s", err, rec.Body.String())
	}
	p := raw.Photos[0]
	if p["caption"] != "The O'Connor Oracle..." {
		t.Errorf("caption = %q", p["caption"])
	}
	if p["sender"] != `"Sam"` {
		t.Errorf("sender = %q", p["sender"])
	}
	if p["group"] != "'Family'" {
		t.Errorf("group = %q", p["group"])
	}
	if got := asciiPunct("a\u2018b\u201ac \u201ed\u201b"); got != "a'b'c \"d'" {
		t.Errorf("asciiPunct = %q", got)
	}
}
