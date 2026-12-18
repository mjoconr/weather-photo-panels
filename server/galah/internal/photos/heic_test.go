package photos

import (
	"bytes"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

// quadrant names the colour of the pixel at (fx, fy) of the image.
func quadrant(img image.Image, fx, fy float64) string {
	b := img.Bounds()
	r, g, bl, _ := img.At(b.Min.X+int(float64(b.Dx())*fx), b.Min.Y+int(float64(b.Dy())*fy)).RGBA()
	r, g, bl = r>>8, g>>8, bl>>8
	switch {
	case r > 180 && g < 80 && bl < 80:
		return "red"
	case g > 120 && r < 80 && bl < 80:
		return "green"
	case bl > 180 && r < 80:
		return "blue"
	case r > 180 && g > 150 && bl < 80:
		return "yellow"
	}
	return "?"
}

// The fixtures are 600x400 pictures (top-left red, top-right green, bottom-left blue,
// bottom-right yellow) written by macOS ImageIO with an orientation tag, the way an
// iPhone stores a rotated photo: an HEIF irot transform plus a matching EXIF orientation.
func TestHEICOrientation(t *testing.T) {
	type quad struct {
		w, h           int
		tl, tr, bl, br string
	}
	cases := map[string]quad{
		"q1": {600, 400, "red", "green", "blue", "yellow"},
		"q3": {600, 400, "yellow", "blue", "green", "red"},
		"q6": {400, 600, "blue", "red", "yellow", "green"},
		"q8": {400, 600, "green", "yellow", "red", "blue"},
	}
	for name, c := range cases {
		data, err := os.ReadFile(filepath.Join("testdata", name+".heic"))
		if err != nil {
			t.Fatal(err)
		}
		if !isHEIF(data) {
			t.Fatalf("%s: not detected as HEIF", name)
		}
		img, format, _, err := decodeOriented(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if format != "heic" {
			t.Errorf("%s: format %s", name, format)
		}
		if img.Bounds().Dx() != c.w || img.Bounds().Dy() != c.h {
			t.Errorf("%s: size %v, want %dx%d", name, img.Bounds(), c.w, c.h)
		}
		got := [4]string{quadrant(img, .25, .25), quadrant(img, .75, .25), quadrant(img, .25, .75), quadrant(img, .75, .75)}
		if want := [4]string{c.tl, c.tr, c.bl, c.br}; got != want {
			t.Errorf("%s: quadrants %v, want %v", name, got, want)
		}
		r, err := Render(data)
		if err != nil {
			t.Fatalf("%s: render: %v", name, err)
		}
		if r.Ext != "heic" || r.Format != "heic" {
			t.Errorf("%s: ext %s format %s", name, r.Ext, r.Format)
		}
		if _, err := jpeg.Decode(bytes.NewReader(r.JPEG)); err != nil {
			t.Errorf("%s: rendered JPEG: %v", name, err)
		}
		if _, _, err := RenderLandscape(data); err != nil {
			t.Errorf("%s: landscape: %v", name, err)
		}
	}
}

func TestHEICTransformDetection(t *testing.T) {
	for name, want := range map[string]bool{"q1": false, "q3": true, "q6": true, "q8": true} {
		data, _ := os.ReadFile(filepath.Join("testdata", name+".heic"))
		if got := heifHasTransform(data); got != want {
			t.Errorf("%s: heifHasTransform %v, want %v", name, got, want)
		}
	}
	for _, b := range [][]byte{nil, []byte("xxxxfty"), append([]byte{0, 0, 0, 24}, []byte("ftypheic")...), {0, 0, 0, 1, 'm', 'e', 't', 'a'}} {
		heifHasTransform(b) // must not panic
	}
}

func TestHEICCorruptIsError(t *testing.T) {
	bad := append([]byte{0, 0, 0, 24}, []byte("ftypheic")...)
	bad = append(bad, make([]byte, 64)...)
	if _, err := Render(bad); err == nil {
		t.Error("expected error for corrupt heic")
	}
}
