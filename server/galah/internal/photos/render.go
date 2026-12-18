// Package photos turns raw photos into the 800x1280 baseline JPEGs the frame displays.
package photos

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png" // register PNG decoder
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/mjoconr/galah/internal/store"
	"github.com/rwcarlsen/goexif/exif"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // register WebP decoder
)

// Frame geometry and encoding parameters.
const (
	FrameW       = 800
	FrameH       = 1280
	ThumbW       = 240
	ThumbH       = 384
	RenderQual   = 88
	ThumbQual    = 80
	maxPixels    = 80_000_000 // refuse decompression bombs
	coverMinAsp  = 0.52       // portrait photos with w/h inside [min,max] are cropped to fill
	coverMaxAsp  = 0.78
	cropTopBias  = 0.25 // when trimming height, remove only 25% of the excess from the top
	bgDarken     = 0.55
	shadowMargin = 28
)

// ErrUnsupported is returned for input formats that cannot be decoded.
var ErrUnsupported = errors.New("unsupported image format")

// Rendered is the result of Render.
type Rendered struct {
	JPEG   []byte          // 800x1280 baseline JPEG
	Thumb  []byte          // 240x384 baseline JPEG
	Format string          // detected input format: jpeg, png, webp
	Ext    string          // file extension for the original (jpg, png, webp)
	SrcW   int             // oriented source width
	SrcH   int             // oriented source height
	Layout string          // "cover" or "blur"
	Sig    store.Signature // perceptual fingerprint of the oriented source
}

// Render decodes data (JPEG, PNG, WebP, HEIC/HEIF),
// applies EXIF orientation, and produces the frame JPEG plus a thumbnail.
func Render(data []byte) (*Rendered, error) {
	src, format, _, err := decodeOriented(data)
	if err != nil {
		return nil, err
	}

	out, layout := compose(src)

	jb, err := encodeJPEG(out, RenderQual)
	if err != nil {
		return nil, err
	}
	thumb := image.NewRGBA(image.Rect(0, 0, ThumbW, ThumbH))
	xdraw.CatmullRom.Scale(thumb, thumb.Bounds(), out, out.Bounds(), xdraw.Src, nil)
	tb, err := encodeJPEG(thumb, ThumbQual)
	if err != nil {
		return nil, err
	}
	ext := map[string]string{"jpeg": "jpg", "png": "png", "webp": "webp", "heic": "heic"}[format]
	if ext == "" {
		ext = "bin"
	}
	return &Rendered{JPEG: jb, Thumb: tb, Format: format, Ext: ext,
		SrcW: src.Bounds().Dx(), SrcH: src.Bounds().Dy(), Layout: layout, Sig: SignatureOf(src)}, nil
}

// decodeOriented decodes JPEG/PNG/WebP/HEIC and applies
// the EXIF orientation. It returns the upright RGBA image, the detected format and the
// orientation that was applied.
func decodeOriented(data []byte) (*image.RGBA, string, int, error) {
	if isHEIF(data) {
		img, orientation, err := decodeHEIFImage(data)
		if err != nil {
			return nil, "", 0, err
		}
		return img, "heic", orientation, nil
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, "", 0, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width*cfg.Height > maxPixels {
		return nil, "", 0, fmt.Errorf("image dimensions %dx%d out of range", cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", 0, fmt.Errorf("decode %s: %w", format, err)
	}
	orientation := 1
	if format == "jpeg" {
		orientation = exifOrientation(data)
	}
	return Orient(toRGBA(img), orientation), format, orientation, nil
}

// compose lays the (already oriented) source out on the 800x1280 canvas.
func compose(src *image.RGBA) (*image.RGBA, string) {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	asp := float64(sw) / float64(sh)
	if sh >= sw && asp >= coverMinAsp && asp <= coverMaxAsp {
		return coverCrop(src), "cover"
	}
	return blurComposite(src), "blur"
}

// coverCrop scales to fill the whole frame, cropping with a top bias so heads aren't clipped.
func coverCrop(src *image.RGBA) *image.RGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	target := float64(FrameW) / float64(FrameH)
	var crop image.Rectangle
	if float64(sw)/float64(sh) > target {
		// too wide: trim width, centred
		cw := int(math.Round(float64(sh) * target))
		x0 := (sw - cw) / 2
		crop = image.Rect(x0, 0, x0+cw, sh)
	} else {
		// too tall: trim height, biased towards keeping the top
		ch := int(math.Round(float64(sw) / target))
		y0 := int(float64(sh-ch) * cropTopBias)
		crop = image.Rect(0, y0, sw, y0+ch)
	}
	dst := image.NewRGBA(image.Rect(0, 0, FrameW, FrameH))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, crop, xdraw.Src, nil)
	return dst
}

// blurComposite draws a blurred, darkened full-bleed copy as background and the
// uncropped photo, crisp and centred, on top with a soft shadow.
func blurComposite(src *image.RGBA) *image.RGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	dst := blurredBackground(src)

	// Fit inside the frame (never cropping).
	scale := math.Min(float64(FrameW)/float64(sw), float64(FrameH)/float64(sh))
	fw := int(math.Round(float64(sw) * scale))
	fh := int(math.Round(float64(sh) * scale))
	if fw > FrameW {
		fw = FrameW
	}
	if fh > FrameH {
		fh = FrameH
	}
	x0, y0 := (FrameW-fw)/2, (FrameH-fh)/2
	fg := image.Rect(x0, y0, x0+fw, y0+fh)
	drawShadow(dst, fg)
	xdraw.CatmullRom.Scale(dst, fg, src, src.Bounds(), xdraw.Src, nil)
	return dst
}

// blurredBackground returns a frame-sized, softly blurred, darkened cover-fill of src.
func blurredBackground(src *image.RGBA) *image.RGBA {
	// Work tiny (50x80) so a few box-blur passes give a very soft look cheaply.
	const tw, th = 50, 80
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	target := float64(tw) / float64(th)
	var crop image.Rectangle
	if float64(sw)/float64(sh) > target {
		cw := int(math.Round(float64(sh) * target))
		x0 := (sw - cw) / 2
		crop = image.Rect(x0, 0, x0+cw, sh)
	} else {
		ch := int(math.Round(float64(sw) / target))
		y0 := (sh - ch) / 2
		crop = image.Rect(0, y0, sw, y0+ch)
	}
	small := image.NewRGBA(image.Rect(0, 0, tw, th))
	xdraw.CatmullRom.Scale(small, small.Bounds(), src, crop, xdraw.Src, nil)
	for i := 0; i < 3; i++ {
		small = boxBlur(small, 2)
	}
	darken(small, bgDarken)
	big := image.NewRGBA(image.Rect(0, 0, FrameW, FrameH))
	xdraw.BiLinear.Scale(big, big.Bounds(), small, small.Bounds(), xdraw.Src, nil)
	return big
}

// boxBlur does a separable box blur of the given radius with edge clamping.
func boxBlur(src *image.RGBA, r int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	tmp := image.NewRGBA(b)
	dst := image.NewRGBA(b)
	n := 2*r + 1
	clamp := func(v, hi int) int {
		if v < 0 {
			return 0
		}
		if v >= hi {
			return hi - 1
		}
		return v
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var rs, gs, bs int
			for k := -r; k <= r; k++ {
				o := src.PixOffset(clamp(x+k, w), y)
				rs += int(src.Pix[o])
				gs += int(src.Pix[o+1])
				bs += int(src.Pix[o+2])
			}
			o := tmp.PixOffset(x, y)
			tmp.Pix[o], tmp.Pix[o+1], tmp.Pix[o+2], tmp.Pix[o+3] = uint8(rs/n), uint8(gs/n), uint8(bs/n), 255
		}
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var rs, gs, bs int
			for k := -r; k <= r; k++ {
				o := tmp.PixOffset(x, clamp(y+k, h))
				rs += int(tmp.Pix[o])
				gs += int(tmp.Pix[o+1])
				bs += int(tmp.Pix[o+2])
			}
			o := dst.PixOffset(x, y)
			dst.Pix[o], dst.Pix[o+1], dst.Pix[o+2], dst.Pix[o+3] = uint8(rs/n), uint8(gs/n), uint8(bs/n), 255
		}
	}
	return dst
}

func darken(img *image.RGBA, f float64) {
	for i := 0; i+3 < len(img.Pix); i += 4 {
		img.Pix[i] = uint8(float64(img.Pix[i]) * f)
		img.Pix[i+1] = uint8(float64(img.Pix[i+1]) * f)
		img.Pix[i+2] = uint8(float64(img.Pix[i+2]) * f)
	}
}

// drawShadow darkens a soft band around rect r, drawn before the photo is placed on top.
func drawShadow(dst *image.RGBA, r image.Rectangle) {
	grow := r.Inset(-shadowMargin).Intersect(dst.Bounds())
	for y := grow.Min.Y; y < grow.Max.Y; y++ {
		for x := grow.Min.X; x < grow.Max.X; x++ {
			dx := math.Max(math.Max(float64(r.Min.X-x), float64(x-(r.Max.X-1))), 0)
			dy := math.Max(math.Max(float64(r.Min.Y-y), float64(y-(r.Max.Y-1))), 0)
			d := math.Hypot(dx, dy)
			if d >= shadowMargin {
				continue
			}
			t := 1 - d/shadowMargin
			f := 1 - 0.45*t*t
			o := dst.PixOffset(x, y)
			dst.Pix[o] = uint8(float64(dst.Pix[o]) * f)
			dst.Pix[o+1] = uint8(float64(dst.Pix[o+1]) * f)
			dst.Pix[o+2] = uint8(float64(dst.Pix[o+2]) * f)
		}
	}
}

// encodeJPEG writes a baseline (non-progressive) JPEG. Go's encoder only emits baseline
// JPEGs, which is what the ESP32-P4 hardware decoder requires.
func encodeJPEG(img image.Image, q int) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// toRGBA converts any decoded image to *image.RGBA with origin (0,0), flattening
// transparency onto white.
func toRGBA(img image.Image) *image.RGBA {
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	switch img.(type) {
	case *image.YCbCr, *image.Gray: // JPEG output: always opaque, fast path
		xdraw.Draw(dst, dst.Bounds(), img, b.Min, xdraw.Src)
		return dst
	}
	xdraw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, xdraw.Src)
	xdraw.Draw(dst, dst.Bounds(), img, b.Min, xdraw.Over)
	return dst
}

// exifOrientation returns the EXIF orientation (1-8), defaulting to 1.
func exifOrientation(data []byte) int {
	x, err := exif.Decode(bytes.NewReader(data))
	if err != nil {
		return 1
	}
	tag, err := x.Get(exif.Orientation)
	if err != nil {
		return 1
	}
	o, err := tag.Int(0)
	if err != nil || o < 1 || o > 8 {
		return 1
	}
	return o
}

// Orient applies an EXIF orientation value (1-8) so the result is upright.
func Orient(src *image.RGBA, o int) *image.RGBA {
	if o <= 1 || o > 8 {
		return src
	}
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	dw, dh := sw, sh
	if o >= 5 {
		dw, dh = sh, sw
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			var sx, sy int
			switch o {
			case 2:
				sx, sy = dw-1-x, y
			case 3:
				sx, sy = dw-1-x, dh-1-y
			case 4:
				sx, sy = x, dh-1-y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, dw-1-x
			case 7:
				sx, sy = dh-1-y, dw-1-x
			case 8:
				sx, sy = dh-1-y, x
			}
			so := src.PixOffset(sx, sy)
			do := dst.PixOffset(x, y)
			copy(dst.Pix[do:do+4], src.Pix[so:so+4])
		}
	}
	return dst
}

// ---- optional HEIC fallback ----

// isHEIF sniffs an ISO-BMFF "ftyp" box with a HEIC/HEIF brand.
func isHEIF(b []byte) bool {
	if len(b) < 12 || string(b[4:8]) != "ftyp" {
		return false
	}
	switch string(b[8:12]) {
	case "heic", "heix", "hevc", "hevx", "heim", "heis", "mif1", "msf1":
		return true
	}
	return false
}

// errNoHEIFConvert means the optional heif-convert fallback is not installed.
var errNoHEIFConvert = errors.New("heif-convert not installed")

// convertHEIF shells out to heif-convert (package libheif-examples) if it is installed.
// WhatsApp always sends JPEG, so this only matters for manual uploads from an iPhone.
func convertHEIF(data []byte) ([]byte, error) {
	bin, err := exec.LookPath("heif-convert")
	if err != nil {
		return nil, errNoHEIFConvert
	}
	dir, err := os.MkdirTemp("", "galah-heic-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in, out := filepath.Join(dir, "in.heic"), filepath.Join(dir, "out.jpg")
	if err := os.WriteFile(in, data, 0o600); err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, "-q", "92", in, out)
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	select {
	case err := <-done:
		if err != nil {
			return nil, fmt.Errorf("heif-convert: %w", err)
		}
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		return nil, errors.New("heif-convert timed out")
	}
	return os.ReadFile(out)
}
