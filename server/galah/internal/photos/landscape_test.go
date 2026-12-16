package photos

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func synth(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 128, 255})
		}
	}
	var b bytes.Buffer
	_ = jpeg.Encode(&b, img, nil)
	return b.Bytes()
}

func TestRenderLandscape(t *testing.T) {
	for _, c := range []struct {
		w, h   int
		layout string
	}{{1600, 900, "cover"}, {1200, 1600, "blur"}, {1000, 1000, "blur"}, {1024, 600, "cover"}} {
		jb, layout, err := RenderLandscape(synth(c.w, c.h))
		if err != nil {
			t.Fatalf("%dx%d: %v", c.w, c.h, err)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(jb))
		if err != nil || cfg.Width != LandW || cfg.Height != LandH {
			t.Errorf("%dx%d: got %dx%d (%v)", c.w, c.h, cfg.Width, cfg.Height, err)
		}
		if layout != c.layout {
			t.Errorf("%dx%d: layout %s, want %s", c.w, c.h, layout, c.layout)
		}
	}
}
