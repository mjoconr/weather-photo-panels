package web

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

func (e *env) setPanelChannel(t *testing.T, device, channel string) string {
	t.Helper()
	devs, _ := e.st.FirmwareDevices(context.Background())
	frame := ""
	for _, d := range devs {
		if d.Device == device {
			frame = d.FrameID
		}
	}
	rec := e.post("/admin/firmware/panels/channel", url.Values{"frame": {frame}, "board": {"jc1060p470"}, "device": {device}, "channel": {channel}})
	if rec.Code != 303 {
		t.Fatalf("set channel: %d %s", rec.Code, rec.Body)
	}
	u, _ := url.Parse(rec.Header().Get("Location"))
	return u.Query().Get("msg")
}

func TestFirmwarePanelChannelOverride(t *testing.T) {
	e := newEnv(t)
	e.uploadFirmware("jc1060p470", "stable", fakeImage(18, "202612160100-aaaaaaa", 4096))
	e.uploadFirmware("jc1060p470", "test", fakeImage(18, "202612160200-bbbbbbb", 4096))
	const dev = "aabbccddeeff"
	offered := func(query string) string {
		_, m := e.manifest(e.token, "jc1060p470", query)
		return m.Version
	}
	// first report creates the panel row
	if got := offered("channel=stable&device=" + dev); got != "202612160100-aaaaaaa" {
		t.Fatalf("stable panel got %q", got)
	}
	// blank placeholder row from a check without a panel id
	offered("channel=stable")

	page := e.do("GET", "/admin/firmware", nil, nil).Body.String()
	if strings.Count(page, `action="/admin/firmware/panels/channel"`) != 1 || !strings.Contains(page, "reports stable") || !strings.Contains(page, "assigned Default") {
		t.Fatalf("admin page before set:\n%s", page)
	}

	// test override while the panel reports stable: newest of either channel
	if msg := e.setPanelChannel(t, dev, "test"); !strings.Contains(msg, "set to test") {
		t.Fatalf("set test: %q", msg)
	}
	_, m := e.manifest(e.token, "jc1060p470", "channel=stable&device="+dev)
	if m.Version != "202612160200-bbbbbbb" || m.Channel != "test" {
		t.Errorf("test override: %+v", m)
	}
	// the reported channel is still recorded as sent
	devs, _ := e.st.FirmwareDevices(context.Background())
	for _, d := range devs {
		if d.Device == dev && (d.Channel != "stable" || d.ChannelOverride != "test" || d.Offered != "202612160200-bbbbbbb") {
			t.Errorf("report after override: %+v", d)
		}
	}
	page = e.do("GET", "/admin/firmware", nil, nil).Body.String()
	if !strings.Contains(page, "reports stable") || !strings.Contains(page, "assigned test") || !strings.Contains(page, `<option value="test" selected>`) {
		t.Errorf("admin page after test override:\n%s", page)
	}
	// another panel is unaffected
	if got := offered("channel=stable&device=112233445566"); got != "202612160100-aaaaaaa" {
		t.Errorf("other panel got %q", got)
	}
	// the blank placeholder is unaffected too
	if got := offered("channel=stable"); got != "202612160100-aaaaaaa" {
		t.Errorf("blank device got %q", got)
	}

	// stable override while the panel reports test
	if msg := e.setPanelChannel(t, dev, "stable"); !strings.Contains(msg, "set to stable") {
		t.Fatalf("set stable: %q", msg)
	}
	_, m = e.manifest(e.token, "jc1060p470", "channel=test&device="+dev)
	if m.Version != "202612160100-aaaaaaa" || m.Channel != "stable" {
		t.Errorf("stable override: %+v", m)
	}

	// cleared (Default): the reported channel applies again
	for _, clear := range []string{"default", ""} {
		e.setPanelChannel(t, dev, "test")
		if msg := e.setPanelChannel(t, dev, clear); !strings.Contains(msg, "Default") {
			t.Fatalf("clear %q: %q", clear, msg)
		}
		if got := offered("channel=test&device=" + dev); got != "202612160200-bbbbbbb" {
			t.Errorf("after clear %q, test panel got %q", clear, got)
		}
		if got := offered("channel=stable&device=" + dev); got != "202612160100-aaaaaaa" {
			t.Errorf("after clear %q, stable panel got %q", clear, got)
		}
	}

	// refusals: unknown channel, blank device, unknown panel, cross-site POST
	if msg := e.setPanelChannel(t, dev, "nightly"); !strings.Contains(msg, "Choose Default") {
		t.Errorf("bad channel: %q", msg)
	}
	rec := e.post("/admin/firmware/panels/channel", url.Values{"board": {"jc1060p470"}, "device": {""}, "channel": {"test"}})
	u, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != 303 || !strings.Contains(u.Query().Get("msg"), "panel with an id") {
		t.Errorf("blank device: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if msg := e.setPanelChannel(t, "ffffffffffff", "test"); !strings.Contains(msg, "Could not set") {
		t.Errorf("unknown panel: %q", msg)
	}
	rec = e.do("POST", "/admin/firmware/panels/channel", []byte("device="+dev+"&channel=test"), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://evil.example.net"})
	if rec.Code != 403 {
		t.Errorf("cross-site: %d", rec.Code)
	}
}
