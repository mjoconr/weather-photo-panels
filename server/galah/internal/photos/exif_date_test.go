package photos

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
	"time"
)

// withExif inserts an APP1 EXIF segment carrying DateTimeOriginal (and optionally
// OffsetTimeOriginal) right after a JPEG's SOI marker.
func withExif(t *testing.T, jpg []byte, stamp, offset string) []byte {
	t.Helper()
	if len(jpg) < 2 || jpg[0] != 0xff || jpg[1] != 0xd8 {
		t.Fatal("not a JPEG")
	}
	le := binary.LittleEndian
	val := append([]byte(stamp), 0)
	offVal := append([]byte(offset), 0)
	// TIFF header (8) + IFD0 (2 + 1*12 + 4) + Exif IFD
	nExif := 1
	if offset != "" {
		nExif = 2
	}
	ifd0 := 8
	exifIFD := ifd0 + 2 + 12 + 4
	dataStart := exifIFD + 2 + nExif*12 + 4
	var tiffBuf bytes.Buffer
	tiffBuf.WriteString("II")
	binary.Write(&tiffBuf, le, uint16(42))
	binary.Write(&tiffBuf, le, uint32(ifd0))
	binary.Write(&tiffBuf, le, uint16(1))
	binary.Write(&tiffBuf, le, uint16(0x8769)) // Exif IFD pointer
	binary.Write(&tiffBuf, le, uint16(4))
	binary.Write(&tiffBuf, le, uint32(1))
	binary.Write(&tiffBuf, le, uint32(exifIFD))
	binary.Write(&tiffBuf, le, uint32(0))
	binary.Write(&tiffBuf, le, uint16(nExif))
	binary.Write(&tiffBuf, le, uint16(0x9003)) // DateTimeOriginal
	binary.Write(&tiffBuf, le, uint16(2))
	binary.Write(&tiffBuf, le, uint32(len(val)))
	binary.Write(&tiffBuf, le, uint32(dataStart))
	if offset != "" {
		binary.Write(&tiffBuf, le, uint16(0x9011)) // OffsetTimeOriginal
		binary.Write(&tiffBuf, le, uint16(2))
		binary.Write(&tiffBuf, le, uint32(len(offVal)))
		binary.Write(&tiffBuf, le, uint32(dataStart+len(val)))
	}
	binary.Write(&tiffBuf, le, uint32(0))
	tiffBuf.Write(val)
	if offset != "" {
		tiffBuf.Write(offVal)
	}
	payload := append([]byte("Exif\x00\x00"), tiffBuf.Bytes()...)
	var out bytes.Buffer
	out.Write(jpg[:2])
	out.Write([]byte{0xff, 0xe1})
	binary.Write(&out, binary.BigEndian, uint16(len(payload)+2))
	out.Write(payload)
	out.Write(jpg[2:])
	return out.Bytes()
}

func TestIngestUsesExifDateTimeOriginal(t *testing.T) {
	in, _ := newIngestor(t)
	in.Loc = time.UTC
	ctx := context.Background()
	upload := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)

	data := withExif(t, jpegBytes(t, splitImage(900, 600, false)), "2026:02:12 09:30:00", "")
	if got, ok := exifTakenAt(data, time.UTC); !ok || !got.Equal(time.Date(2026, 2, 12, 9, 30, 0, 0, time.UTC)) {
		t.Fatalf("exifTakenAt = %v %v", got, ok)
	}
	o, err := in.IngestOutcome(ctx, data, Meta{Source: "upload", Sender: "Alex", TakenAt: upload})
	if err != nil || o.Photo == nil {
		t.Fatalf("ingest: %v", err)
	}
	if want := time.Date(2026, 2, 12, 9, 30, 0, 0, time.UTC); !o.Photo.TakenAt.Equal(want) {
		t.Errorf("taken_at = %v, want EXIF %v", o.Photo.TakenAt, want)
	}

	// Offset present: the offset wins over loc.
	adl, err := time.LoadLocation("Australia/Adelaide")
	if err != nil {
		t.Fatal(err)
	}
	data = withExif(t, jpegBytes(t, splitImage(800, 600, true)), "2026:03:01 12:00:00", "+02:00")
	if got, ok := exifTakenAt(data, adl); !ok || !got.Equal(time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("offset exifTakenAt = %v %v", got, ok)
	}
	// No offset: read in loc.
	data = withExif(t, jpegBytes(t, splitImage(700, 600, false)), "2026:03:01 12:00:00", "")
	if got, ok := exifTakenAt(data, adl); !ok || !got.Equal(time.Date(2026, 3, 1, 12, 0, 0, 0, adl)) {
		t.Errorf("local exifTakenAt = %v %v", got, ok)
	}
}

func TestIngestWithoutExifKeepsTakenAt(t *testing.T) {
	in, _ := newIngestor(t)
	when := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	o, err := in.IngestOutcome(context.Background(), jpegBytes(t, splitImage(640, 480, false)), Meta{Source: "upload", TakenAt: when})
	if err != nil || o.Photo == nil {
		t.Fatalf("ingest: %v", err)
	}
	if !o.Photo.TakenAt.Equal(when) {
		t.Errorf("taken_at = %v, want caller %v", o.Photo.TakenAt, when)
	}
}

func TestIngestBogusExifDateFallsBack(t *testing.T) {
	in, _ := newIngestor(t)
	in.Loc = time.UTC
	when := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	for i, stamp := range []string{"0000:00:00 00:00:00", "1970:01:01 00:00:00", "1989:12:31 23:59:59", "not a date", time.Now().Add(72 * time.Hour).Format(exifTimeLayout)} {
		data := withExif(t, jpegBytes(t, splitImage(600+i*10, 480, i%2 == 0)), stamp, "")
		if got, ok := exifTakenAt(data, time.UTC); ok {
			t.Errorf("%q accepted as %v", stamp, got)
		}
		in, _ := newIngestor(t) // fresh store: similar test pictures must not dedupe each other
		in.Loc = time.UTC
		o, err := in.IngestOutcome(context.Background(), data, Meta{Source: "upload", TakenAt: when})
		if err != nil || o.Photo == nil {
			t.Fatalf("%q ingest: %v (%+v)", stamp, err, o)
		}
		if !o.Photo.TakenAt.Equal(when) {
			t.Errorf("%q: taken_at = %v, want fallback %v", stamp, o.Photo.TakenAt, when)
		}
	}
}
