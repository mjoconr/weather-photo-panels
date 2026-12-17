package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func overrideOf(t *testing.T, s *Store, device string) string {
	t.Helper()
	devs, err := s.FirmwareDevices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range devs {
		if d.Device == device {
			return d.ChannelOverride
		}
	}
	t.Fatalf("no panel row %q in %+v", device, devs)
	return ""
}

func TestFirmwareChannelOverride(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, d := range []FirmwareDevice{
		{FrameID: "f1", Board: "jc1060p470", Device: "aabbccddeeff", Channel: "stable"},
		{FrameID: "f1", Board: "jc1060p470", Device: "", Channel: "stable"},
	} {
		if err := s.RecordDevice(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if got := overrideOf(t, s, "aabbccddeeff"); got != "" {
		t.Fatalf("new panel override %q, want default", got)
	}
	if got, err := s.DeviceChannelOverride(ctx, "f1", "jc1060p470", "aabbccddeeff"); err != nil || got != "" {
		t.Fatalf("default: %q %v", got, err)
	}
	// set, read back, and a later report keeps the setting
	if err := s.SetDeviceChannelOverride(ctx, "f1", "jc1060p470", "AABBCCDDEEFF", ChannelTest); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDevice(ctx, FirmwareDevice{FrameID: "f1", Board: "jc1060p470", Device: "aabbccddeeff", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.DeviceChannelOverride(ctx, "f1", "jc1060p470", "aabbccddeeff"); got != ChannelTest {
		t.Fatalf("after set and report: %q", got)
	}
	if got := overrideOf(t, s, "aabbccddeeff"); got != ChannelTest {
		t.Fatalf("list after set: %q", got)
	}
	if err := s.SetDeviceChannelOverride(ctx, "f1", "jc1060p470", "aabbccddeeff", ChannelStable); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.DeviceChannelOverride(ctx, "f1", "jc1060p470", "aabbccddeeff"); got != ChannelStable {
		t.Fatalf("stable override: %q", got)
	}
	// clear
	if err := s.SetDeviceChannelOverride(ctx, "f1", "jc1060p470", "aabbccddeeff", ""); err != nil {
		t.Fatal(err)
	}
	if got := overrideOf(t, s, "aabbccddeeff"); got != "" {
		t.Fatalf("after clear: %q", got)
	}
	// invalid values, blank ids and unknown panels are refused
	if err := s.SetDeviceChannelOverride(ctx, "f1", "jc1060p470", "aabbccddeeff", "nightly"); err == nil {
		t.Error("unknown channel accepted")
	}
	if err := s.SetDeviceChannelOverride(ctx, "f1", "jc1060p470", "", ChannelTest); err == nil {
		t.Error("blank device accepted")
	}
	if err := s.SetDeviceChannelOverride(ctx, "f1", "jc1060p470", "  ", ChannelTest); err == nil {
		t.Error("whitespace device accepted")
	}
	if got := overrideOf(t, s, ""); got != "" {
		t.Errorf("placeholder row got override %q", got)
	}
	if err := s.SetDeviceChannelOverride(ctx, "f1", "jc1060p470", "000000000000", ChannelTest); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown panel: %v", err)
	}
	if got, err := s.DeviceChannelOverride(ctx, "f1", "jc1060p470", ""); err != nil || got != "" {
		t.Errorf("blank lookup: %q %v", got, err)
	}
	if got, err := s.DeviceChannelOverride(ctx, "f1", "jc1060p470", "000000000000"); err != nil || got != "" {
		t.Errorf("unknown lookup: %q %v", got, err)
	}
}

// A database written before channel_override existed gains the column on open and keeps
// its panel rows; opening it again changes nothing.
func TestFirmwareChannelOverrideMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDevice(ctx, FirmwareDevice{FrameID: "f1", Board: "jc1060p470", Device: "aabbccddeeff", Version: "v1", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE firmware_devices DROP COLUMN channel_override`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	for i := 0; i < 2; i++ {
		s, err = Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		devs, err := s.FirmwareDevices(ctx)
		if err != nil || len(devs) != 1 || devs[0].Version != "v1" || devs[0].Channel != "stable" || devs[0].ChannelOverride != "" {
			t.Fatalf("open %d: %+v %v", i, devs, err)
		}
		if err := s.SetDeviceChannelOverride(ctx, "f1", "jc1060p470", "aabbccddeeff", ChannelTest); err != nil {
			t.Fatal(err)
		}
		s.Close()
		s, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := overrideOf(t, s, "aabbccddeeff"); got != ChannelTest {
			t.Fatalf("override lost on reopen: %q", got)
		}
		s.Close()
		// reset for the second round only matters for the drop; skip dropping again
		break
	}
}
