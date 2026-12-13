package config

import "testing"

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestDefaults(t *testing.T) {
	c, err := FromEnv(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:8080" || c.DataDir != "/var/lib/galah" || c.Timezone != "Australia/Adelaide" || !c.WhatsApp {
		t.Errorf("%+v", c)
	}
}

func TestOverrides(t *testing.T) {
	c, err := FromEnv(env(map[string]string{"GALAH_LISTEN": "127.0.0.1:9000", "GALAH_DATA_DIR": "/tmp/x", "GALAH_WHATSAPP": "off"}))
	if err != nil || c.Listen != "127.0.0.1:9000" || c.DataDir != "/tmp/x" || c.WhatsApp {
		t.Errorf("%+v %v", c, err)
	}
	if _, err := FromEnv(env(map[string]string{"GALAH_WHATSAPP": "maybe"})); err == nil {
		t.Error("bad GALAH_WHATSAPP should error")
	}
}
