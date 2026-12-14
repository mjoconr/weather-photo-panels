// Package config reads galah's environment configuration.
package config

import (
	"fmt"
	"os"
	"strings"
)

// Config is the runtime configuration.
type Config struct {
	Listen   string // GALAH_LISTEN, default 127.0.0.1:8080
	DataDir  string // GALAH_DATA_DIR, default /var/lib/galah
	Timezone string // GALAH_TIMEZONE, default Australia/Adelaide
	WhatsApp bool   // GALAH_WHATSAPP=off disables the listener (default on)
	WALogLvl string // GALAH_WA_LOG_LEVEL, default WARN
	// HealthToken is GALAH_HEALTH_TOKEN. /healthz answers direct loopback requests without
	// it; other callers must send it as a bearer token. Empty = loopback only.
	HealthToken string
}

// FromEnv loads configuration using getenv (os.Getenv in production).
func FromEnv(getenv func(string) string) (Config, error) {
	c := Config{
		Listen:   or(getenv("GALAH_LISTEN"), "127.0.0.1:8080"),
		DataDir:  or(getenv("GALAH_DATA_DIR"), "/var/lib/galah"),
		Timezone: or(getenv("GALAH_TIMEZONE"), "Australia/Adelaide"),
		WALogLvl: or(getenv("GALAH_WA_LOG_LEVEL"), "WARN"),
		WhatsApp: true,
	}
	c.HealthToken = strings.TrimSpace(getenv("GALAH_HEALTH_TOKEN"))
	switch strings.ToLower(strings.TrimSpace(getenv("GALAH_WHATSAPP"))) {
	case "", "on", "1", "true", "yes":
	case "off", "0", "false", "no":
		c.WhatsApp = false
	default:
		return c, fmt.Errorf("GALAH_WHATSAPP must be on or off")
	}
	return c, nil
}

// Load reads the process environment.
func Load() (Config, error) { return FromEnv(os.Getenv) }

func or(v, def string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return def
}
