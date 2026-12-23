package web

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image/png"
	"net/url"
	"strings"
	"testing"
)

func TestSiteIconRoutes(t *testing.T) {
	e := newEnv(t)
	want := map[string]string{
		"icon.svg":     "image/svg+xml",
		"icon-32.png":  "image/png",
		"icon-180.png": "image/png",
		"icon-512.png": "image/png",
		"favicon.ico":  "image/x-icon",
	}
	for name, ctype := range want {
		var bodies [][]byte
		for _, base := range []string{"/admin/static/", "/u/assets/"} {
			r := e.do("GET", base+name, nil, nil)
			if r.Code != 200 || r.Header().Get("Content-Type") != ctype || r.Body.Len() == 0 {
				t.Errorf("%s%s => %d %q (%d bytes)", base, name, r.Code, r.Header().Get("Content-Type"), r.Body.Len())
			}
			bodies = append(bodies, r.Body.Bytes())
		}
		if len(bodies) == 2 && !bytes.Equal(bodies[0], bodies[1]) {
			t.Errorf("%s differs between admin and upload paths", name)
		}
	}
	for _, size := range []int{180, 512} {
		r := e.do("GET", fmt.Sprintf("/u/assets/icon-%d.png", size), nil, nil)
		cfg, err := png.DecodeConfig(bytes.NewReader(r.Body.Bytes()))
		if err != nil || cfg.Width != size || cfg.Height != size {
			t.Errorf("icon-%d.png: %v %dx%d", size, err, cfg.Width, cfg.Height)
		}
	}
	if svg := e.do("GET", "/admin/static/icon.svg", nil, nil).Body.String(); !strings.Contains(svg, "<svg") || strings.Contains(svg, "<script") {
		t.Errorf("icon.svg is not a plain SVG: %.80s", svg)
	}

	fav := e.do("GET", "/favicon.ico", nil, nil)
	if fav.Code != 200 || fav.Header().Get("Content-Type") != "image/x-icon" {
		t.Fatalf("/favicon.ico => %d %q", fav.Code, fav.Header().Get("Content-Type"))
	}
	b := fav.Body.Bytes()
	if len(b) < 6 || binary.LittleEndian.Uint16(b[0:2]) != 0 || binary.LittleEndian.Uint16(b[2:4]) != 1 {
		t.Fatalf("/favicon.ico is not an ICO file")
	}
	if n := binary.LittleEndian.Uint16(b[4:6]); n < 2 {
		t.Errorf("favicon.ico has %d images, want 16 and 32 px at least", n)
	}
	if !bytes.Equal(b, e.do("GET", "/u/assets/favicon.ico", nil, nil).Body.Bytes()) {
		t.Error("/favicon.ico differs from the upload-path favicon")
	}
}

func TestAdminPagesLinkSiteIcon(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/admin/photos", "/admin/feeds", "/admin/panels", "/admin/upload", "/admin/settings", "/admin/accounts"} {
		r := e.do("GET", p, nil, nil)
		if r.Code != 200 {
			t.Errorf("%s => %d", p, r.Code)
			continue
		}
		body := r.Body.String()
		for _, w := range []string{`rel="icon" href="/admin/static/icon.svg`, `rel="apple-touch-icon" href="/admin/static/icon-180.png`,
			`class="brand-icon" src="/admin/static/icon.svg`} {
			if !strings.Contains(body, w) {
				t.Errorf("%s missing %s", p, w)
			}
		}
		if strings.Contains(body, `href="data:,"`) {
			t.Errorf("%s still blanks the favicon", p)
		}
	}
}

func TestPhonePagesLinkSiteIcon(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f, _ := e.st.FirstFeed(ctx)
	tok := e.makeLink(f.ID, url.Values{})
	page := e.do("GET", "/u/"+tok, nil, nil).Body.String()
	for _, w := range []string{`rel="apple-touch-icon" href="/u/assets/icon-180.png"`, `rel="icon" href="/u/assets/icon.svg"`} {
		if !strings.Contains(page, w) {
			t.Errorf("upload page missing %s", w)
		}
	}
	if strings.Contains(page, "/admin/") {
		t.Error("upload page references /admin, which is not public")
	}
	m := e.do("GET", "/u/m/"+tok, nil, nil).Body.String()
	if !strings.Contains(m, `"/u/assets/icon-180.png"`) || !strings.Contains(m, `"/u/assets/icon-512.png"`) {
		t.Errorf("manifest icons: %s", m)
	}
	for _, p := range []string{"/u/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "/u/assets/nope.png"} {
		nf := e.do("GET", p, nil, nil)
		if nf.Code != 404 {
			t.Errorf("%s => %d", p, nf.Code)
		}
	}
	nf := e.do("GET", "/u/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", nil, nil).Body.String()
	if !strings.Contains(nf, `rel="icon" href="/u/assets/icon.svg"`) {
		t.Error("link-not-found page has no icon")
	}
}
