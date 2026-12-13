package photos

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

// splitImage returns a w x h image whose left (or top, if vertical) half is red and the rest blue.
func splitImage(w, h int, vertical bool) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			first := x < w/2
			if vertical {
				first = y < h/2
			}
			if first {
				img.Set(x, y, color.RGBA{220, 30, 30, 255})
			} else {
				img.Set(x, y, color.RGBA{30, 30, 220, 255})
			}
		}
	}
	return img
}

func jpegBytes(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// withOrientation injects an EXIF APP1 segment carrying the orientation tag after SOI.
func withOrientation(jpg []byte, o byte) []byte {
	tiff := []byte{'M', 'M', 0, 42, 0, 0, 0, 8, // header, IFD at 8
		0, 1, // one entry
		0x01, 0x12, 0, 3, 0, 0, 0, 1, 0, o, 0, 0, // Orientation, SHORT, count 1, value
		0, 0, 0, 0} // no next IFD
	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := []byte{0xFF, 0xE1, byte((len(payload) + 2) >> 8), byte((len(payload) + 2) & 0xFF)}
	seg = append(seg, payload...)
	out := append([]byte{}, jpg[:2]...)
	out = append(out, seg...)
	return append(out, jpg[2:]...)
}

// jpegMarkers reports whether the stream has a baseline (SOF0) and/or progressive (SOF2) frame header.
func jpegMarkers(b []byte) (baseline, progressive bool) {
	for i := 2; i+4 < len(b); {
		if b[i] != 0xFF {
			i++
			continue
		}
		m := b[i+1]
		switch {
		case m == 0xC0:
			baseline = true
		case m == 0xC2:
			progressive = true
		}
		if m == 0xDA { // start of scan: stop
			return
		}
		if m == 0xD8 || (m >= 0xD0 && m <= 0xD7) || m == 0x01 || m == 0xFF {
			i += 2
			continue
		}
		i += 2 + int(b[i+2])<<8 + int(b[i+3])
	}
	return
}

func decodeJPEG(t *testing.T, b []byte) image.Image {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return img
}

func near(c color.Color, r, g, b int, tol int) bool {
	cr, cg, cb, _ := c.RGBA()
	abs := func(x int) int {
		if x < 0 {
			return -x
		}
		return x
	}
	return abs(int(cr>>8)-r) <= tol && abs(int(cg>>8)-g) <= tol && abs(int(cb>>8)-b) <= tol
}

func checkFrame(t *testing.T, r *Rendered) image.Image {
	t.Helper()
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(r.JPEG))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Width != 800 || cfg.Height != 1280 {
		t.Fatalf("rendered %dx%d, want 800x1280", cfg.Width, cfg.Height)
	}
	if base, prog := jpegMarkers(r.JPEG); !base || prog {
		t.Fatalf("rendered JPEG must be baseline (SOF0=%v, SOF2 progressive=%v)", base, prog)
	}
	tc, err := jpeg.DecodeConfig(bytes.NewReader(r.Thumb))
	if err != nil || tc.Width != 240 || tc.Height != 384 {
		t.Fatalf("thumb %v %v, want 240x384", tc, err)
	}
	if base, prog := jpegMarkers(r.Thumb); !base || prog {
		t.Fatal("thumb must be baseline")
	}
	return decodeJPEG(t, r.JPEG)
}

func TestRenderPortraitCovers(t *testing.T) {
	for _, dim := range [][2]int{{600, 960}, {750, 1000}} {
		r, err := Render(jpegBytes(t, splitImage(dim[0], dim[1], true)))
		if err != nil {
			t.Fatal(err)
		}
		img := checkFrame(t, r)
		if r.Layout != "cover" {
			t.Errorf("%v: layout %s, want cover", dim, r.Layout)
		}
		// Fills the frame edge to edge: corners are photo colours, not black.
		if !near(img.At(3, 3), 220, 30, 30, 40) || !near(img.At(796, 1276), 30, 30, 220, 40) {
			t.Errorf("%v: corners not photo colours", dim)
		}
	}
}

func TestRenderLandscapeBlurredBackground(t *testing.T) {
	r, err := Render(jpegBytes(t, splitImage(1600, 900, false)))
	if err != nil {
		t.Fatal(err)
	}
	img := checkFrame(t, r)
	if r.Layout != "blur" {
		t.Fatalf("layout %s, want blur", r.Layout)
	}
	// Foreground is the whole, uncropped photo: 800x450 centred => rows 415..865.
	if !near(img.At(6, 640), 220, 30, 30, 45) {
		t.Errorf("left edge of photo should be red, got %v", img.At(6, 640))
	}
	if !near(img.At(793, 640), 30, 30, 220, 45) {
		t.Errorf("right edge of photo should be blue, got %v", img.At(793, 640))
	}
	// Background is non-black (blurred, darkened copy), but darker than the crisp photo.
	var sum int
	for _, p := range [][2]int{{10, 10}, {790, 10}, {10, 1270}, {790, 1270}, {400, 100}, {400, 1180}} {
		cr, cg, cb, _ := img.At(p[0], p[1]).RGBA()
		lum := int(cr>>8+cg>>8+cb>>8) / 3
		if lum < 15 {
			t.Errorf("background at %v is too dark/black: %d", p, lum)
		}
		sum += lum
	}
	if avg := sum / 6; avg > 110 {
		t.Errorf("background should be darkened, avg luminance %d", avg)
	}
	// Background must be blurred: smooth across the red/blue boundary at the top rows.
	a, b := img.At(380, 100), img.At(420, 100)
	ar, _, ab, _ := a.RGBA()
	br, _, bb, _ := b.RGBA()
	if d := int(ar>>8) - int(br>>8); d > 80 || d < -80 {
		t.Errorf("background not blurred across boundary: %v vs %v", a, b)
	}
	_ = ab
	_ = bb
	// Rows just above the photo are in the shadow band: darker than far background is fine,
	// but the band must not be pure black.
	if cr, cg, cb, _ := img.At(400, 412).RGBA(); cr>>8+cg>>8+cb>>8 < 10 {
		t.Error("shadow band is pure black")
	}
}

func TestRenderSquareUsesBlur(t *testing.T) {
	r, err := Render(jpegBytes(t, splitImage(1000, 1000, false)))
	if err != nil {
		t.Fatal(err)
	}
	checkFrame(t, r)
	if r.Layout != "blur" {
		t.Errorf("square photo layout %s, want blur (no heavy crop)", r.Layout)
	}
}

func TestRenderAppliesEXIFOrientation(t *testing.T) {
	// Stored landscape 400x300: left half red, right half blue. Orientation 6 = rotate 90 CW,
	// so upright it's 300x400 portrait with RED ON TOP and BLUE ON THE BOTTOM.
	data := withOrientation(jpegBytes(t, splitImage(400, 300, false)), 6)
	if got := exifOrientation(data); got != 6 {
		t.Fatalf("exifOrientation = %d, want 6", got)
	}
	r, err := Render(data)
	if err != nil {
		t.Fatal(err)
	}
	img := checkFrame(t, r)
	if r.SrcW != 300 || r.SrcH != 400 {
		t.Errorf("oriented source %dx%d, want 300x400", r.SrcW, r.SrcH)
	}
	if r.Layout != "cover" {
		t.Errorf("layout %s, want cover after rotation", r.Layout)
	}
	if !near(img.At(400, 100), 220, 30, 30, 45) || !near(img.At(400, 1180), 30, 30, 220, 45) {
		t.Errorf("rotation wrong: top=%v bottom=%v", img.At(400, 100), img.At(400, 1180))
	}
}

func TestOrientAllEight(t *testing.T) {
	const sw, sh = 3, 2
	src := image.NewRGBA(image.Rect(0, 0, sw, sh))
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			src.Set(x, y, color.RGBA{uint8(x*40 + 10), uint8(y*100 + 10), 77, 255})
		}
	}
	forward := map[int]func(x, y int) (int, int){
		1: func(x, y int) (int, int) { return x, y },
		2: func(x, y int) (int, int) { return sw - 1 - x, y },
		3: func(x, y int) (int, int) { return sw - 1 - x, sh - 1 - y },
		4: func(x, y int) (int, int) { return x, sh - 1 - y },
		5: func(x, y int) (int, int) { return y, x },
		6: func(x, y int) (int, int) { return sh - 1 - y, x },
		7: func(x, y int) (int, int) { return sh - 1 - y, sw - 1 - x },
		8: func(x, y int) (int, int) { return y, sw - 1 - x },
	}
	for o := 1; o <= 8; o++ {
		dst := Orient(src, o)
		wantW, wantH := sw, sh
		if o >= 5 {
			wantW, wantH = sh, sw
		}
		if dst.Bounds().Dx() != wantW || dst.Bounds().Dy() != wantH {
			t.Fatalf("orientation %d: size %v", o, dst.Bounds())
		}
		for y := 0; y < sh; y++ {
			for x := 0; x < sw; x++ {
				dx, dy := forward[o](x, y)
				if dst.RGBAAt(dx, dy) != src.RGBAAt(x, y) {
					t.Fatalf("orientation %d: src(%d,%d) not at dst(%d,%d)", o, x, y, dx, dy)
				}
			}
		}
	}
}

func TestRenderPNG(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, splitImage(640, 480, false)); err != nil {
		t.Fatal(err)
	}
	r, err := Render(b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	checkFrame(t, r)
	if r.Format != "png" || r.Ext != "png" {
		t.Errorf("format %s ext %s", r.Format, r.Ext)
	}
}

func TestRenderWebP(t *testing.T) {
	// 1x1 lossless WebP.
	data, _ := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	r, err := Render(data)
	if err != nil {
		t.Fatalf("webp: %v", err)
	}
	checkFrame(t, r)
	if r.Format != "webp" {
		t.Errorf("format %s", r.Format)
	}
}

func TestRenderRejectsGarbageAndHEIC(t *testing.T) {
	if _, err := Render([]byte("definitely not an image")); !errors.Is(err, ErrUnsupported) {
		t.Errorf("garbage: %v", err)
	}
	heic := append([]byte{0, 0, 0, 24}, []byte("ftypheic")...)
	heic = append(heic, make([]byte, 16)...)
	if !isHEIF(heic) {
		t.Error("isHEIF should recognise heic brand")
	}
	if isHEIF(jpegBytes(t, splitImage(10, 10, false))) {
		t.Error("jpeg misdetected as heif")
	}
	// Without heif-convert on PATH we get a clear, typed error (or a decode error if it is installed).
	if _, err := Render(heic); err == nil {
		t.Error("expected error for bogus heic")
	}
}
