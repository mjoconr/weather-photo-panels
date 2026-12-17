package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestFirmwareDevicesUnifyMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP INDEX IF EXISTS firmware_devices_panel_uq;
INSERT INTO firmware_devices (frame_id, board, device, version, slot, state, channel, offered, seen_at, channel_override) VALUES
 ('weather7', 'jc1060p470', 'aabbccddeeff', 'v-old', 'ota_0', 'valid', 'stable', 'v-old', 1000, 'test'),
 ('main',     'jc1060p470', 'aabbccddeeff', 'v-new', 'ota_1', 'valid', 'stable', 'v-stable', 2000, ''),
 ('main',     'jc1060p470', '',             'v-x',   'ota_0', 'valid', 'stable', '', 1500, ''),
 ('other',    'jc1060p470', '',             'v-y',   'ota_0', 'valid', 'stable', '', 1600, ''),
 ('main',     'jc8012p4a1', '112233445566', 'v-a',   'ota_0', 'valid', 'stable', '', 500, '')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	for i := 0; i < 2; i++ { // second open: nothing left to merge
		s, err = Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		devs, err := s.FirmwareDevices(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var mine []FirmwareDevice
		blank := 0
		for _, d := range devs {
			if d.Device == "aabbccddeeff" {
				mine = append(mine, d)
			}
			if d.Device == "" {
				blank++
			}
		}
		if len(devs) != 4 || len(mine) != 1 || blank != 2 {
			t.Fatalf("open %d: %d rows, %+v", i, len(devs), devs)
		}
		d := mine[0]
		if d.FrameID != "main" || d.Version != "v-new" || d.Slot != "ota_1" || d.Offered != "v-stable" || d.SeenAt.Unix() != 2000 {
			t.Errorf("open %d: newest row not kept: %+v", i, d)
		}
		if d.ChannelOverride != ChannelTest {
			t.Errorf("open %d: channel setting lost: %q", i, d.ChannelOverride)
		}
		if got, _ := s.DeviceChannelOverride(ctx, "jc1060p470", "aabbccddeeff"); got != ChannelTest {
			t.Errorf("open %d: lookup %q", i, got)
		}
		s.Close()
	}
}

func TestFirmwareDeviceFrameSwitchKeepsRow(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	if err := s.RecordDevice(ctx, FirmwareDevice{FrameID: "weather7", Board: "jc1060p470", Device: "aabbccddeeff", Version: "v1", Channel: "test", SeenAt: t0}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDeviceChannelOverride(ctx, "jc1060p470", "aabbccddeeff", ChannelTest); err != nil {
		t.Fatal(err)
	}
	// same panel now reports with another frame
	if err := s.RecordDevice(ctx, FirmwareDevice{FrameID: "main", Board: "jc1060p470", Device: "aabbccddeeff", Version: "v2", Channel: "stable", SeenAt: t0.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	devs, _ := s.FirmwareDevices(ctx)
	if len(devs) != 1 || devs[0].FrameID != "main" || devs[0].Version != "v2" || devs[0].ChannelOverride != ChannelTest {
		t.Fatalf("after frame switch: %+v", devs)
	}
	if got, _ := s.DeviceChannelOverride(ctx, "jc1060p470", "aabbccddeeff"); got != ChannelTest {
		t.Errorf("override after switch: %q", got)
	}
	// reports without an id stay per frame, and can be removed
	_ = s.RecordDevice(ctx, FirmwareDevice{FrameID: "main", Board: "jc1060p470", Device: ""})
	_ = s.RecordDevice(ctx, FirmwareDevice{FrameID: "other", Board: "jc1060p470", Device: ""})
	if err := s.DeleteDeviceRow(ctx, "other", "jc1060p470"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDeviceRow(ctx, "other", "jc1060p470"); err != ErrNotFound {
		t.Errorf("second remove: %v", err)
	}
	devs, _ = s.FirmwareDevices(ctx)
	if len(devs) != 2 {
		t.Errorf("rows after remove: %+v", devs)
	}
}

func TestMovePanelToken(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	first, _ := s.FirstFrame(ctx)
	second, err := s.CreateFrame(ctx, "Second")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := s.StartPairing(ctx, "aabbccddeeff", "jc1060p470")
	_ = s.ApprovePairing(ctx, p.ID, first.ID, "Kitchen")
	res, _ := s.PollPairing(ctx, p.ID, p.PollSecret)
	if err := s.RecordDevice(ctx, FirmwareDevice{FrameID: first.ID, Board: "jc1060p470", Device: "aabbccddeeff"}); err != nil {
		t.Fatal(err)
	}
	_ = s.SetDeviceChannelOverride(ctx, "jc1060p470", "aabbccddeeff", ChannelTest)
	toks, _ := s.PanelTokens(ctx)
	if _, err := s.MovePanelToken(ctx, toks[0].ID, "nosuch"); err == nil {
		t.Error("unknown frame accepted")
	}
	moved, err := s.MovePanelToken(ctx, toks[0].ID, second.ID)
	if err != nil || moved.FrameID != second.ID {
		t.Fatalf("move: %+v %v", moved, err)
	}
	if f, ok := s.FrameForToken(ctx, res.Token); !ok || f.ID != second.ID {
		t.Errorf("token after move: %+v %v", f, ok)
	}
	devs, _ := s.FirmwareDevices(ctx)
	if len(devs) != 1 || devs[0].FrameID != second.ID || devs[0].ChannelOverride != ChannelTest {
		t.Errorf("device row after move: %+v", devs)
	}
	_ = s.RevokePanelToken(ctx, toks[0].ID)
	if _, err := s.MovePanelToken(ctx, toks[0].ID, first.ID); err != ErrNotFound {
		t.Errorf("move revoked: %v", err)
	}
}
