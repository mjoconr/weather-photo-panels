package photos

// Photo date from EXIF: uploads (web and phone links) arrive with TakenAt = upload
// time, and WhatsApp document photos can carry the camera's date too. When the file
// has a valid EXIF DateTimeOriginal, that becomes the photo's taken_at.

import (
	"bytes"
	"encoding/binary"
	"strings"
	"time"

	"github.com/gen2brain/h265/heic"
	"github.com/rwcarlsen/goexif/exif"
	"github.com/rwcarlsen/goexif/tiff"
)

const exifTimeLayout = "2006:01:02 15:04:05"

// exifDateTimeOriginal returns the raw EXIF DateTimeOriginal string and its
// OffsetTimeOriginal ("+10:30"), if any.
func exifDateTimeOriginal(data []byte) (stamp, offset string) {
	if isHEIF(data) {
		// Read from the original HEIC, before any heif-convert fallback (which writes JPEG without EXIF).
		ex, err := heic.DecodeExif(bytes.NewReader(data))
		if err != nil {
			return "", ""
		}
		return strings.TrimRight(ex.DateTimeOriginal, "\x00"), ""
	}
	x, err := exif.Decode(bytes.NewReader(data))
	if err != nil {
		return "", ""
	}
	tag, err := x.Get(exif.DateTimeOriginal)
	if err != nil || tag.Format() != tiff.StringVal {
		return "", ""
	}
	stamp = strings.TrimRight(string(tag.Val), "\x00")
	return stamp, jpegOffsetTimeOriginal(data)
}

// jpegOffsetTimeOriginal reads EXIF OffsetTimeOriginal (tag 0x9011, "+10:30") from a
// JPEG's APP1 Exif segment. goexif does not expose that tag, so the TIFF structure is
// walked directly. Returns "" when absent or malformed.
func jpegOffsetTimeOriginal(data []byte) string {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return ""
	}
	i := 2
	for i+4 <= len(data) {
		if data[i] != 0xff {
			return ""
		}
		marker := data[i+1]
		if marker == 0xda || marker == 0xd9 { // start of scan: no more metadata
			return ""
		}
		n := int(data[i+2])<<8 | int(data[i+3])
		if n < 2 || i+2+n > len(data) {
			return ""
		}
		seg := data[i+4 : i+2+n]
		if marker == 0xe1 && len(seg) > 6 && string(seg[:6]) == "Exif\x00\x00" {
			return tiffOffsetTimeOriginal(seg[6:])
		}
		i += 2 + n
	}
	return ""
}

func tiffOffsetTimeOriginal(b []byte) string {
	if len(b) < 8 {
		return ""
	}
	var bo binary.ByteOrder
	switch string(b[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return ""
	}
	if bo.Uint16(b[2:4]) != 42 {
		return ""
	}
	entry := func(off int) (tag, typ uint16, count, val uint32, ok bool) {
		if off < 0 || off+12 > len(b) {
			return 0, 0, 0, 0, false
		}
		e := b[off : off+12]
		return bo.Uint16(e[0:2]), bo.Uint16(e[2:4]), bo.Uint32(e[4:8]), bo.Uint32(e[8:12]), true
	}
	ifd := func(off int) (n int, start int, ok bool) {
		if off < 0 || off+2 > len(b) {
			return 0, 0, false
		}
		return int(bo.Uint16(b[off : off+2])), off + 2, true
	}
	n, start, ok := ifd(int(bo.Uint32(b[4:8])))
	if !ok {
		return ""
	}
	exifOff := -1
	for k := 0; k < n; k++ {
		if tag, _, _, val, ok := entry(start + k*12); ok && tag == 0x8769 {
			exifOff = int(val)
		}
	}
	if exifOff < 0 {
		return ""
	}
	n, start, ok = ifd(exifOff)
	if !ok {
		return ""
	}
	for k := 0; k < n; k++ {
		tag, typ, count, val, ok := entry(start + k*12)
		if !ok || tag != 0x9011 || typ != 2 || count == 0 || count > 16 {
			continue
		}
		var raw []byte
		if count <= 4 {
			raw = b[start+k*12+8 : start+k*12+8+int(count)]
		} else {
			v := int(val)
			if v < 0 || v+int(count) > len(b) {
				return ""
			}
			raw = b[v : v+int(count)]
		}
		return strings.TrimSpace(strings.TrimRight(string(raw), "\x00"))
	}
	return ""
}

// exifTakenAt returns the photo's EXIF DateTimeOriginal. Without an offset it is read
// in loc (galah's timezone; time.Local when loc is nil). ok is false when there is no
// DateTimeOriginal or it is not a plausible date (year before 1990, or more than a day
// in the future), such as a camera clock reset to "0000:00:00".
func exifTakenAt(data []byte, loc *time.Location) (t time.Time, ok bool) {
	stamp, offset := exifDateTimeOriginal(data)
	stamp = strings.TrimSpace(stamp)
	if stamp == "" {
		return time.Time{}, false
	}
	if loc == nil {
		loc = time.Local
	}
	if offset = strings.TrimSpace(offset); offset != "" {
		if v, err := time.Parse(exifTimeLayout+" -07:00", stamp+" "+offset); err == nil {
			t = v
		} else if v, err := time.Parse(exifTimeLayout+" -0700", stamp+" "+offset); err == nil {
			t = v
		}
	}
	if t.IsZero() {
		v, err := time.ParseInLocation(exifTimeLayout, stamp, loc)
		if err != nil {
			return time.Time{}, false
		}
		t = v
	}
	if t.Year() < 1990 || t.After(time.Now().Add(24*time.Hour)) {
		return time.Time{}, false
	}
	return t, true
}
