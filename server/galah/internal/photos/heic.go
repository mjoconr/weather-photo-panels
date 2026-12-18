package photos

// HEIC/HEIF decoding. iPhone and Apple Photos pictures are usually HEIC. They are
// decoded in-process by the pure-Go decoder github.com/gen2brain/h265/heic (no cgo,
// no external program, no system library), so a plain static Linux binary handles
// them. If that decoder refuses a file, galah falls back to heif-convert (package
// libheif-examples) when it is installed.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"

	"github.com/gen2brain/h265/heic"
)

// decodeHEIFImage decodes a HEIC/HEIF still and returns it upright, plus the
// orientation that was applied (1 when the container transforms did it all).
func decodeHEIFImage(data []byte) (*image.RGBA, int, error) {
	img, err := decodeHEIFPure(data)
	if err == nil {
		return img.rgba, img.orientation, nil
	}
	pureErr := err
	conv, cerr := convertHEIF(data)
	if cerr != nil {
		if errors.Is(cerr, errNoHEIFConvert) {
			return nil, 0, fmt.Errorf("%w: could not decode HEIC image: %v", ErrUnsupported, pureErr)
		}
		return nil, 0, fmt.Errorf("%w: could not decode HEIC image: %v; heif-convert: %v", ErrUnsupported, pureErr, cerr)
	}
	cfg, format, derr := image.DecodeConfig(bytes.NewReader(conv))
	if derr != nil {
		return nil, 0, fmt.Errorf("%w: heif-convert output: %v", ErrUnsupported, derr)
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width*cfg.Height > maxPixels {
		return nil, 0, fmt.Errorf("image dimensions %dx%d out of range", cfg.Width, cfg.Height)
	}
	dec, _, derr := image.Decode(bytes.NewReader(conv))
	if derr != nil {
		return nil, 0, fmt.Errorf("decode %s: %w", format, derr)
	}
	// heif-convert applies the container transforms and writes no EXIF orientation.
	return toRGBA(dec), 1, nil
}

type heifDecoded struct {
	rgba        *image.RGBA
	orientation int
}

func decodeHEIFPure(data []byte) (*heifDecoded, error) {
	cfg, err := heic.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("heic: %w", err)
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width*cfg.Height > maxPixels {
		return nil, fmt.Errorf("image dimensions %dx%d out of range", cfg.Width, cfg.Height)
	}
	img, err := heic.Decode(bytes.NewReader(data), heic.Options{AutoRotate: true, FrameSizeLimit: maxPixels})
	if err != nil {
		return nil, fmt.Errorf("heic: %w", err)
	}
	rgba := toRGBA(img)
	orientation := 1
	// Apple writes the rotation both as an HEIF irot/imir transform and as EXIF
	// orientation. AutoRotate applies the transforms, so EXIF is only used when the
	// container carries no rotation or mirror of its own (otherwise it would turn twice).
	if !heifHasTransform(data) {
		if ex, err := heic.DecodeExif(bytes.NewReader(data)); err == nil && ex.Orientation >= 2 && ex.Orientation <= 8 {
			orientation = ex.Orientation
			rgba = Orient(rgba, orientation)
		}
	}
	return &heifDecoded{rgba: rgba, orientation: orientation}, nil
}

// heifHasTransform reports whether the HEIF item properties contain a rotation
// (irot with a non-zero angle) or a mirror (imir). It walks ISO-BMFF boxes and only
// looks inside meta/iprp/ipco, so compressed image data cannot cause a false match.
func heifHasTransform(b []byte) bool {
	return walkBoxes(b, 0, len(b), 0, false)
}

func walkBoxes(b []byte, start, end, depth int, inIPCO bool) bool {
	if depth > 6 {
		return false
	}
	for off := start; off+8 <= end; {
		size := int(binary.BigEndian.Uint32(b[off : off+4]))
		typ := string(b[off+4 : off+8])
		hdr := 8
		switch size {
		case 1:
			if off+16 > end {
				return false
			}
			size64 := binary.BigEndian.Uint64(b[off+8 : off+16])
			if size64 > uint64(end-off) {
				return false
			}
			size, hdr = int(size64), 16
		case 0:
			size = end - off
		}
		if size < hdr || off+size > end {
			return false
		}
		body, bodyEnd := off+hdr, off+size
		switch typ {
		case "meta":
			body += 4 // FullBox version/flags
			if body <= bodyEnd && walkBoxes(b, body, bodyEnd, depth+1, false) {
				return true
			}
		case "iprp":
			if walkBoxes(b, body, bodyEnd, depth+1, false) {
				return true
			}
		case "ipco":
			if walkBoxes(b, body, bodyEnd, depth+1, true) {
				return true
			}
		case "irot":
			if inIPCO && body < bodyEnd && b[body]&3 != 0 {
				return true
			}
		case "imir":
			if inIPCO {
				return true
			}
		}
		off += size
	}
	return false
}
