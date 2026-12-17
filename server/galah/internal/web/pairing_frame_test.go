package web

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func flashMsg(rec *httptest.ResponseRecorder) string {
	u, _ := url.Parse(rec.Header().Get("Location"))
	return u.Query().Get("msg")
}

func TestPairSwitchFrame(t *testing.T) {
	e := newEnv(t)
	first, _ := e.st.FirstFrame(t.Context())
	second, err := e.st.CreateFrame(t.Context(), "Second frame")
	if err != nil {
		t.Fatal(err)
	}
	const dev = "aabbccddeeff"
	_, p := e.pairRequest(dev, "jc1060p470")
	e.post("/admin/pair/approve", url.Values{"id": {p.RequestID}, "frame": {first.ID}, "label": {"Kitchen panel"}})
	_, got := e.pairPoll(p.RequestID, p.PollSecret)
	if got.Token == "" {
		t.Fatalf("no token: %+v", got)
	}
	e.uploadFirmware("jc1060p470", "stable", fakeImage(18, "202612160100-aaaaaaa", 4096))
	e.uploadFirmware("jc1060p470", "test", fakeImage(18, "202612160200-bbbbbbb", 4096))
	e.manifest(got.Token, "jc1060p470", "channel=stable&device="+dev)
	e.post("/admin/firmware/panels/channel", url.Values{"board": {"jc1060p470"}, "device": {dev}, "channel": {"test"}})

	page := e.do("GET", "/admin/pair", nil, nil).Body.String()
	if !strings.Contains(page, `action="/admin/pair/frame"`) || !strings.Contains(page, "Switch frame") {
		t.Fatalf("no frame switcher:\n%s", page)
	}
	if !strings.Contains(e.do("GET", "/admin/firmware", nil, nil).Body.String(), "Kitchen panel &middot; ") {
		t.Error("firmware Panels list lacks the paired label")
	}

	toks, _ := e.st.PanelTokens(t.Context())
	rec := e.do("POST", "/admin/pair/frame", []byte("id="+toks[0].ID+"&frame_id="+second.ID), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://evil.example.net"})
	if rec.Code != 403 {
		t.Fatalf("cross-site: %d", rec.Code)
	}
	if msg := flashMsg(e.post("/admin/pair/frame", url.Values{"id": {toks[0].ID}, "frame_id": {second.ID}})); msg != "Kitchen panel now shows Second frame." {
		t.Fatalf("switch: %q", msg)
	}
	toks, _ = e.st.PanelTokens(t.Context())
	if toks[0].FrameID != second.ID {
		t.Errorf("token frame: %+v", toks[0])
	}
	devs, _ := e.st.FirmwareDevices(t.Context())
	n := 0
	for _, d := range devs {
		if d.Device == dev {
			n++
			if d.FrameID != second.ID || d.ChannelOverride != "test" {
				t.Errorf("device row: %+v", d)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d rows for the panel", n)
	}
	if rec := e.do("GET", "/api/v1/photos.json", nil, map[string]string{"Authorization": "Bearer " + got.Token}); rec.Code != 200 {
		t.Errorf("photos after switch: %d", rec.Code)
	}
	if _, m := e.manifest(got.Token, "jc1060p470", "channel=stable&device="+dev); m.Version != "202612160200-bbbbbbb" {
		t.Errorf("channel setting after switch: %+v", m)
	}
	page = e.do("GET", "/admin/pair", nil, nil).Body.String()
	if !strings.Contains(page, `<option value="`+second.ID+`" selected>`) {
		t.Errorf("new frame not preselected:\n%s", page)
	}
	if msg := flashMsg(e.post("/admin/pair/frame", url.Values{"id": {toks[0].ID}, "frame_id": {"nosuch"}})); !strings.Contains(msg, "Not moved") {
		t.Errorf("bad frame: %q", msg)
	}
}

func TestFirmwareRemoveBlankRow(t *testing.T) {
	e := newEnv(t)
	e.manifest(e.token, "jc1060p470", "channel=stable") // no device id
	first, _ := e.st.FirstFrame(t.Context())
	page := e.do("GET", "/admin/firmware", nil, nil).Body.String()
	if !strings.Contains(page, `action="/admin/firmware/panels/remove"`) {
		t.Fatalf("no Remove for the blank row:\n%s", page)
	}
	if msg := flashMsg(e.post("/admin/firmware/panels/remove", url.Values{"frame": {first.ID}, "board": {"jc1060p470"}})); msg != "Removed the old report." {
		t.Fatalf("remove: %q", msg)
	}
	if devs, _ := e.st.FirmwareDevices(t.Context()); len(devs) != 0 {
		t.Errorf("rows left: %+v", devs)
	}
	rec := e.do("POST", "/admin/firmware/panels/remove", []byte("frame=x&board=jc1060p470"), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://evil.example.net"})
	if rec.Code != 403 {
		t.Errorf("cross-site: %d", rec.Code)
	}
}
