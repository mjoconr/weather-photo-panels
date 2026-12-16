package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/url"
	"strings"
	"testing"

	"github.com/mjoconr/galah/internal/store"
)

// fakeImage builds the start of an ESP-IDF app image: header (magic 0xE9, chip id at 12),
// a segment header, then esp_app_desc_t with version and project name.
func fakeImage(chip int, version string, size int) []byte {
	b := make([]byte, size)
	b[0] = 0xE9
	binary.LittleEndian.PutUint16(b[12:], uint16(chip))
	binary.LittleEndian.PutUint32(b[32:], 0xABCD5432)
	copy(b[48:80], version)
	copy(b[80:112], "weather_panel")
	for i := 512; i < size; i++ {
		b[i] = byte(i * 7)
	}
	return b
}

func (e *env) uploadFirmware(board, channel string, data []byte) string {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("board", board)
	_ = mw.WriteField("channel", channel)
	fw, _ := mw.CreateFormFile("firmware", "weather_panel.bin")
	_, _ = fw.Write(data)
	mw.Close()
	rec := e.do("POST", "/admin/firmware", buf.Bytes(), map[string]string{
		"Content-Type": mw.FormDataContentType(), "Origin": "https://galah.example.com"})
	if rec.Code != 303 {
		e.t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	u, _ := url.Parse(rec.Header().Get("Location"))
	return u.Query().Get("msg")
}

func (e *env) manifest(token, board, query string) (int, FirmwareManifest) {
	e.t.Helper()
	rec := e.do("GET", "/api/v1/firmware/"+board+"/latest?"+query, nil, map[string]string{"Authorization": "Bearer " + token})
	var m FirmwareManifest
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			e.t.Fatal(err)
		}
	}
	return rec.Code, m
}

func TestParseAppImage(t *testing.T) {
	img, err := ParseAppImage(fakeImage(18, "202612161305-abc1234", 4096))
	if err != nil || img.Chip != 18 || img.Version != "202612161305-abc1234" || img.Project != "weather_panel" {
		t.Fatalf("%+v %v", img, err)
	}
	bad := fakeImage(18, "v1", 4096)
	bad[0] = 0
	if _, err := ParseAppImage(bad); err == nil {
		t.Error("bad magic accepted")
	}
	bad = fakeImage(18, "v1", 4096)
	bad[32] = 0
	if _, err := ParseAppImage(bad); err == nil {
		t.Error("missing app description accepted")
	}
	if _, err := ParseAppImage(fakeImage(18, "bad version!", 4096)); err == nil {
		t.Error("odd version accepted")
	}
	if _, err := ParseAppImage([]byte{0xE9, 1, 2}); err == nil {
		t.Error("short image accepted")
	}
}

func TestFirmwareManifestAndDownload(t *testing.T) {
	e := newEnv(t)
	if code, _ := e.manifest(e.token, "jc1060p470", "channel=stable"); code != 204 {
		t.Fatalf("no firmware: %d", code)
	}
	img := fakeImage(18, "202612161305-abc1234", 100_000)
	if msg := e.uploadFirmware("jc1060p470", "stable", img); !strings.Contains(msg, "Uploaded") {
		t.Fatalf("upload: %q", msg)
	}
	code, m := e.manifest(e.token, "jc1060p470", "channel=stable&current=202612150000-0000000&slot=ota_0&state=valid&device=AABBCCDDEEFF")
	sum := sha256.Sum256(img)
	if code != 200 || m.Version != "202612161305-abc1234" || m.Size != int64(len(img)) || m.SHA256 != hex.EncodeToString(sum[:]) || m.Board != "jc1060p470" {
		t.Fatalf("manifest %d %+v", code, m)
	}
	rec := e.do("GET", m.URL, nil, map[string]string{"Authorization": "Bearer " + e.token})
	if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), img) || rec.Header().Get("Content-Length") != "100000" {
		t.Fatalf("download %d len %d", rec.Code, rec.Body.Len())
	}
	// auth: manifest and download need a frame token
	for _, p := range []string{"/api/v1/firmware/jc1060p470/latest", m.URL} {
		if rec := e.do("GET", p, nil, nil); rec.Code != 401 {
			t.Errorf("%s without token: %d", p, rec.Code)
		}
		if rec := e.do("GET", p, nil, map[string]string{"Authorization": "Bearer nope"}); rec.Code != 401 {
			t.Errorf("%s bad token: %d", p, rec.Code)
		}
	}
	// a second frame's token works too (each panel has its own frame)
	sis, err := e.st.CreateFrame(context.Background(), "Second")
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := e.manifest(sis.Token, "jc1060p470", ""); code != 200 {
		t.Errorf("second frame: %d", code)
	}
	// the image belongs to its board only
	if rec := e.do("GET", strings.Replace(m.URL, "jc1060p470", "jc8012p4a1", 1), nil, map[string]string{"Authorization": "Bearer " + e.token}); rec.Code != 404 {
		t.Errorf("other board path: %d", rec.Code)
	}
	if code, _ := e.manifest(e.token, "nosuchboard", ""); code != 404 {
		t.Errorf("unknown board: %d", code)
	}
	if code, _ := e.manifest(e.token, "jc1060p470", "channel=beta"); code != 400 {
		t.Errorf("unknown channel: %d", code)
	}
	// the report is kept and shown
	devs, _ := e.st.FirmwareDevices(context.Background())
	var mine *store.FirmwareDevice
	for i := range devs {
		if devs[i].Device == "aabbccddeeff" {
			mine = &devs[i]
		}
	}
	if mine == nil || mine.Version != "202612150000-0000000" || mine.Slot != "ota_0" || mine.State != "valid" || mine.Offered != "202612161305-abc1234" {
		t.Fatalf("device report: %+v", devs)
	}
	page := e.do("GET", "/admin/firmware", nil, nil).Body.String()
	for _, want := range []string{"202612161305-abc1234", "aabbccddeeff", "ota_0", "offered 202612161305-abc1234"} {
		if !strings.Contains(page, want) {
			t.Errorf("admin page lacks %q", want)
		}
	}
}

func TestFirmwareUploadChecks(t *testing.T) {
	e := newEnv(t)
	if msg := e.uploadFirmware("jc4827w543", "stable", fakeImage(18, "v1", 4096)); !strings.Contains(msg, "chip 18") {
		t.Errorf("wrong chip: %q", msg)
	}
	if msg := e.uploadFirmware("jc1060p470", "stable", []byte("hello, not firmware at all")); !strings.Contains(msg, "refused") {
		t.Errorf("junk: %q", msg)
	}
	if msg := e.uploadFirmware("jc1060p470", "nightly", fakeImage(18, "v1", 4096)); !strings.Contains(msg, "Choose") {
		t.Errorf("bad channel: %q", msg)
	}
	e.uploadFirmware("jc1060p470", "test", fakeImage(18, "v1", 4096))
	if msg := e.uploadFirmware("jc1060p470", "test", fakeImage(18, "v1", 4096)); !strings.Contains(msg, "already") {
		t.Errorf("duplicate: %q", msg)
	}
	// cross-site upload is refused like every admin POST
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("board", "jc1060p470")
	mw.Close()
	if rec := e.do("POST", "/admin/firmware", buf.Bytes(), map[string]string{"Content-Type": mw.FormDataContentType(), "Origin": "https://evil.example.net"}); rec.Code != 403 {
		t.Errorf("cross-site: %d", rec.Code)
	}
}

func TestFirmwareChannelsPromoteDelete(t *testing.T) {
	e := newEnv(t)
	e.uploadFirmware("jc1060p470", "stable", fakeImage(18, "202612160100-aaaaaaa", 4096))
	e.uploadFirmware("jc1060p470", "test", fakeImage(18, "202612160200-bbbbbbb", 4096))
	if _, m := e.manifest(e.token, "jc1060p470", "channel=stable"); m.Version != "202612160100-aaaaaaa" {
		t.Errorf("stable got %q", m.Version)
	}
	_, m := e.manifest(e.token, "jc1060p470", "channel=test")
	if m.Version != "202612160200-bbbbbbb" || m.Channel != "test" {
		t.Errorf("test got %+v", m)
	}
	list, _ := e.st.ListFirmware(context.Background())
	var testID int64
	for _, f := range list {
		if f.Channel == "test" {
			testID = f.ID
		}
	}
	e.post("/admin/firmware/"+fwItoa(testID)+"/promote", url.Values{})
	if _, m := e.manifest(e.token, "jc1060p470", "channel=stable"); m.Version != "202612160200-bbbbbbb" {
		t.Errorf("after promote stable got %q", m.Version)
	}
	// deleting the promoted copy brings back the older stable image
	list, _ = e.st.ListFirmware(context.Background())
	for _, f := range list {
		if f.Channel == "stable" && f.Version == "202612160200-bbbbbbb" {
			e.post("/admin/firmware/"+fwItoa(f.ID)+"/delete", url.Values{})
		}
	}
	if _, m := e.manifest(e.token, "jc1060p470", "channel=stable"); m.Version != "202612160100-aaaaaaa" {
		t.Errorf("after delete stable got %q", m.Version)
	}
	// only the newest five per board and channel are kept
	for i := 0; i < 7; i++ {
		e.uploadFirmware("jc8012p4a1", "test", fakeImage(18, "20261216030"+fwItoa(int64(i))+"-ccccccc", 4096))
	}
	list, _ = e.st.ListFirmware(context.Background())
	n := 0
	for _, f := range list {
		if f.Board == "jc8012p4a1" {
			n++
		}
	}
	if n != 5 {
		t.Errorf("kept %d images, want 5", n)
	}
}

func fwItoa(n int64) string { return fmtInt(n) }

func fmtInt(n int64) string {
	var b [20]byte
	i := len(b)
	if n == 0 {
		return "0"
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
