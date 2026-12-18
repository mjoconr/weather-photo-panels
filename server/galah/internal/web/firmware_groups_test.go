package web

import (
	"strings"
	"testing"
)

// TestFirmwareImagesGroupedByBoard: /admin/firmware lists Images under one subheading
// per board (panel type), known boards in FirmwareBoards order, newest image first
// within each board.
func TestFirmwareImagesGroupedByBoard(t *testing.T) {
	e := newEnv(t)
	if page := e.do("GET", "/admin/firmware", nil, nil).Body.String(); !strings.Contains(page, "No firmware uploaded yet.") || strings.Contains(page, "class=\"board-head\"") {
		t.Fatalf("empty images list:\n%s", page)
	}
	// uploaded interleaved, 10.1-inch first
	e.uploadFirmware("jc8012p4a1", "test", fakeImage(18, "202612180100-aaaaaaa", 4096))
	e.uploadFirmware("jc1060p470", "stable", fakeImage(18, "202612180200-bbbbbbb", 4096))
	e.uploadFirmware("jc8012p4a1", "stable", fakeImage(18, "202612180300-ccccccc", 4096))
	e.uploadFirmware("jc4827w543", "test", fakeImage(9, "202612180400-ddddddd", 4096))
	e.uploadFirmware("jc1060p470", "test", fakeImage(18, "202612180500-eeeeeee", 4096))

	page := e.do("GET", "/admin/firmware", nil, nil).Body.String()
	heads := []string{
		"<h4 class=\"board-head\">7-inch JC1060P470C (ESP32-P4) <small>jc1060p470 &middot; 2 images</small></h4>",
		"<h4 class=\"board-head\">10.1-inch JC8012P4A1C (ESP32-P4) <small>jc8012p4a1 &middot; 2 images</small></h4>",
		"<h4 class=\"board-head\">4.3-inch JC4827W543 (ESP32-S3) <small>jc4827w543 &middot; 1 image</small></h4>",
	}
	last := -1
	for _, h := range heads {
		i := strings.Index(page, h)
		if i < 0 {
			t.Fatalf("missing board heading %s:\n%s", h, page)
		}
		if i < last {
			t.Fatalf("board headings out of order: %s", h)
		}
		last = i
	}
	if n := strings.Count(page, "class=\"board-head\""); n != 3 {
		t.Errorf("want 3 board headings, got %d", n)
	}
	pos := func(s string) int {
		i := strings.Index(page, s)
		if i < 0 {
			t.Fatalf("missing %s", s)
		}
		return i
	}
	h7, h10, h43 := pos(heads[0]), pos(heads[1]), pos(heads[2])
	newer7, older7 := pos("<strong>202612180500-eeeeeee</strong>"), pos("<strong>202612180200-bbbbbbb</strong>")
	newer10, older10 := pos("<strong>202612180300-ccccccc</strong>"), pos("<strong>202612180100-aaaaaaa</strong>")
	small := pos("<strong>202612180400-ddddddd</strong>")
	if !(h7 < newer7 && newer7 < older7 && older7 < h10) {
		t.Errorf("7-inch images not grouped newest first under their heading")
	}
	if !(h10 < newer10 && newer10 < older10 && older10 < h43) {
		t.Errorf("10.1-inch images not grouped newest first under their heading")
	}
	if !(h43 < small) {
		t.Errorf("4.3-inch image not under its heading")
	}
	if strings.Contains(page, "No firmware uploaded yet.") {
		t.Error("empty message shown with images present")
	}
}
