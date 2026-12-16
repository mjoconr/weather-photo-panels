package photos

// Landscape rendering for the 7" weather panel (1024x600). The portrait frame
// (800x1280) is unchanged; this is only used when a frame asks for
// ?size=1024x600. It renders from the stored original, so nothing is cropped
// twice.

import (
	"fmt"
	"image"
	"os"

	xdraw "golang.org/x/image/draw"
)

// Landscape geometry.
const (
	LandW = 1024
	LandH = 600
	// landCoverMinAsp: sources at least this wide (w/h) fill the 1024x600 frame,
	// cropped. Narrower (portrait, square) sources keep the whole picture on a
	// blurred background, as the portrait frame does for landscape photos.
	landCoverMinAsp = 1.2
	// landCropTopBias: when trimming height, take only 30% of the excess from
	// the top, so faces near the top stay in view.
	landCropTopBias = 0.3
)

// RenderLandscape renders an original photo as a 1024x600 baseline JPEG.
// It returns the JPEG and the layout used ("cover" or "blur").
func RenderLandscape(data []byte) ([]byte, string, error) {
	src, _, _, err := decodeOriented(data)
	if err != nil {
		return nil, "", err
	}
	out, layout := composeLandscape(src)
	jb, err := encodeJPEG(out, RenderQual)
	if err != nil {
		return nil, "", err
	}
	return jb, layout, nil
}

func composeLandscape(src *image.RGBA) (*image.RGBA, string) {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	if float64(sw)/float64(sh) >= landCoverMinAsp {
		return coverCropSize(src, LandW, LandH, landCropTopBias), "cover"
	}
	return blurCompositeSize(src, LandW, LandH), "blur"
}

// coverCropSize scales src to fill w x h, cropping the overflow: width centred,
// height biased towards keeping the top.
func coverCropSize(src *image.RGBA, w, h int, topBias float64) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	target := float64(w) / float64(h)
	var crop image.Rectangle
	if float64(sw)/float64(sh) > target {
		cw := int(float64(sh)*target + 0.5)
		x0 := b.Min.X + (sw-cw)/2
		crop = image.Rect(x0, b.Min.Y, x0+cw, b.Max.Y)
	} else {
		ch := int(float64(sw)/target + 0.5)
		y0 := b.Min.Y + int(float64(sh-ch)*topBias)
		crop = image.Rect(b.Min.X, y0, b.Max.X, y0+ch)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, crop, xdraw.Src, nil)
	return dst
}

// blurCompositeSize puts a blurred, darkened, full-bleed copy of src behind the
// uncropped photo, fitted inside w x h and centred, with a soft shadow.
func blurCompositeSize(src *image.RGBA, w, h int) *image.RGBA {
	dst := coverCropSize(src, w, h, 0.5)
	small := image.NewRGBA(image.Rect(0, 0, w/8, h/8))
	xdraw.ApproxBiLinear.Scale(small, small.Bounds(), dst, dst.Bounds(), xdraw.Src, nil)
	boxBlur(small, 3)
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), small, small.Bounds(), xdraw.Src, nil)
	darken(dst, bgDarken)

	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	margin := shadowMargin * h / FrameH
	scale := min(float64(w-2*margin)/float64(sw), float64(h-2*margin)/float64(sh))
	fw, fh := max(1, int(float64(sw)*scale)), max(1, int(float64(sh)*scale))
	x0, y0 := (w-fw)/2, (h-fh)/2
	fit := image.Rect(x0, y0, x0+fw, y0+fh)
	drawShadow(dst, fit)
	xdraw.CatmullRom.Scale(dst, fit, src, src.Bounds(), xdraw.Src, nil)
	return dst
}

// LandscapePath returns the cached 1024x600 rendering of a photo.
func (in *Ingestor) LandscapePath(id string) string {
	return in.Dir + "/landscape/" + id + ".jpg"
}

// OriginalPath returns the stored original of a photo.
func (in *Ingestor) OriginalPath(id, ext string) string {
	return in.Dir + "/originals/" + id + "." + ext
}

// Landscape returns the cached 1024x600 JPEG for a photo, rendering it from the
// original on first use. When the original is gone it falls back to the stored
// 800x1280 rendering.
func (in *Ingestor) Landscape(id, origExt string) ([]byte, error) {
	cache := in.LandscapePath(id)
	if b, err := os.ReadFile(cache); err == nil && len(b) > 0 {
		return b, nil
	}
	data, err := os.ReadFile(in.OriginalPath(id, origExt))
	if err != nil {
		if data, err = os.ReadFile(in.RenderedPath(id)); err != nil {
			return nil, fmt.Errorf("landscape %s: %w", id, err)
		}
	}
	jb, _, err := RenderLandscape(data)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(in.Dir+"/landscape", 0o755); err == nil {
		tmp := cache + ".tmp"
		if os.WriteFile(tmp, jb, 0o644) == nil {
			_ = os.Rename(tmp, cache)
		}
	}
	return jb, nil
}
