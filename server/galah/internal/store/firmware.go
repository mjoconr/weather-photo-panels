package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Firmware images for the weather panels (over-the-air updates).
//
// An admin uploads an ESP-IDF app image (.bin) for one board and channel. Panels ask
// for the newest image of their board on their channel and report what they run, which
// is kept per device for the admin page. Images are kept in the database (a few MB each)
// and only the newest firmwareKeep per board and channel are kept.
const schemaFirmware = `
CREATE TABLE IF NOT EXISTS firmware (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	board      TEXT NOT NULL,
	channel    TEXT NOT NULL,
	version    TEXT NOT NULL,
	project    TEXT NOT NULL DEFAULT '',
	chip       INTEGER NOT NULL DEFAULT -1,
	size       INTEGER NOT NULL,
	sha256     TEXT NOT NULL,
	notes      TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	data       BLOB NOT NULL,
	UNIQUE (board, channel, version)
);
CREATE INDEX IF NOT EXISTS firmware_latest_idx ON firmware (board, channel, id DESC);
CREATE TABLE IF NOT EXISTS firmware_devices (
	frame_id  TEXT NOT NULL,
	board     TEXT NOT NULL,
	device    TEXT NOT NULL DEFAULT '',
	version   TEXT NOT NULL DEFAULT '',
	slot      TEXT NOT NULL DEFAULT '',
	state     TEXT NOT NULL DEFAULT '',
	channel   TEXT NOT NULL DEFAULT '',
	offered   TEXT NOT NULL DEFAULT '',
	seen_at   INTEGER NOT NULL,
	PRIMARY KEY (frame_id, board, device)
);
`

// Firmware channels.
const (
	ChannelStable = "stable"
	ChannelTest   = "test"
)

// firmwareKeep is how many images are kept per board and channel.
const firmwareKeep = 5

// ErrFirmwareExists is returned when the board and channel already have that version.
var ErrFirmwareExists = errors.New("that version is already uploaded for this board and channel")

// Firmware is one uploaded image (Data is only filled by FirmwareData).
type Firmware struct {
	ID        int64
	Board     string
	Channel   string
	Version   string
	Project   string
	Chip      int
	Size      int64
	SHA256    string
	Notes     string
	CreatedAt time.Time
	Data      []byte
}

// FirmwareDevice is the last report from one panel.
type FirmwareDevice struct {
	FrameID string
	Board   string
	Device  string // panel id (its MAC), "" for older firmware
	Version string // running version
	Slot    string // running app partition, e.g. ota_0
	State   string // valid | pending | ...
	Channel string
	Offered string // version galah offered in its reply ("" = none)
	SeenAt  time.Time
	// ChannelOverride is the channel set for this panel in /admin/firmware:
	// "" (Default: use the channel the panel reports), "stable" or "test".
	ChannelOverride string
}

// ValidChannelOverride reports whether c may be stored as a panel's channel override
// ("" = Default).
func ValidChannelOverride(c string) bool { return c == "" || ValidChannel(c) }

// ValidChannel reports whether c is a known channel.
func ValidChannel(c string) bool { return c == ChannelStable || c == ChannelTest }

func (s *Store) migrateFirmware(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, schemaFirmware); err != nil {
		return err
	}
	// Per-panel channel set from /admin/firmware ("" = use the channel the panel reports).
	// Added in place so existing databases keep every panel row.
	if err := s.addColumn(ctx, "firmware_devices", "channel_override", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	return s.unifyFirmwareDevices(ctx)
}

// unifyFirmwareDevices makes firmware_devices hold one row per physical panel
// (board, device) instead of one per frame, so a panel that moves to another frame
// keeps its row and its channel setting. Rows are merged into the most recently seen
// one; if that row has no channel setting, the most recent setting from an older row
// is kept. Reports without a panel id (device ”) stay one row per frame. Idempotent.
func (s *Store) unifyFirmwareDevices(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	type row struct {
		id       int64
		override string
	}
	groups := map[[2]string][]row{}
	var order [][2]string
	rows, err := tx.QueryContext(ctx, `SELECT rowid, board, device, channel_override FROM firmware_devices
		WHERE device <> '' ORDER BY seen_at DESC, rowid DESC`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var r row
		var board, device string
		if err := rows.Scan(&r.id, &board, &device, &r.override); err != nil {
			rows.Close()
			return err
		}
		k := [2]string{board, device}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range order {
		g := groups[k]
		if len(g) < 2 {
			continue
		}
		keep := g[0]
		if keep.override == "" {
			for _, r := range g[1:] {
				if r.override != "" {
					keep.override = r.override
					break
				}
			}
		}
		for _, r := range g[1:] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM firmware_devices WHERE rowid = ?`, r.id); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE firmware_devices SET channel_override = ? WHERE rowid = ?`, keep.override, keep.id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS firmware_devices_panel_uq ON firmware_devices (board, device) WHERE device <> ''`); err != nil {
		return err
	}
	return tx.Commit()
}

// AddFirmware stores an image and prunes old images of the same board and channel.
func (s *Store) AddFirmware(ctx context.Context, f Firmware) (Firmware, error) {
	if !ValidChannel(f.Channel) {
		return Firmware{}, fmt.Errorf("unknown channel %q", f.Channel)
	}
	if f.Board == "" || f.Version == "" || len(f.Data) == 0 {
		return Firmware{}, errors.New("board, version and data are required")
	}
	sum := sha256.Sum256(f.Data)
	f.SHA256 = hex.EncodeToString(sum[:])
	f.Size = int64(len(f.Data))
	if f.CreatedAt.IsZero() {
		f.CreatedAt = time.Now()
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO firmware (board, channel, version, project, chip, size, sha256, notes, created_at, data)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.Board, f.Channel, f.Version, f.Project, f.Chip, f.Size, f.SHA256, f.Notes, f.CreatedAt.Unix(), f.Data)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return Firmware{}, ErrFirmwareExists
		}
		return Firmware{}, err
	}
	f.ID, _ = res.LastInsertId()
	_, err = s.db.ExecContext(ctx, `DELETE FROM firmware WHERE board = ? AND channel = ? AND id NOT IN
		(SELECT id FROM firmware WHERE board = ? AND channel = ? ORDER BY id DESC LIMIT ?)`,
		f.Board, f.Channel, f.Board, f.Channel, firmwareKeep)
	f.Data = nil
	return f, err
}

const firmwareCols = `id, board, channel, version, project, chip, size, sha256, notes, created_at`

func scanFirmware(sc interface{ Scan(...any) error }) (Firmware, error) {
	var f Firmware
	var created int64
	err := sc.Scan(&f.ID, &f.Board, &f.Channel, &f.Version, &f.Project, &f.Chip, &f.Size, &f.SHA256, &f.Notes, &created)
	f.CreatedAt = time.Unix(created, 0).UTC()
	return f, err
}

// LatestFirmware is the newest image a panel on channel should run: the newest stable
// image, or for the test channel the newest image of either channel.
func (s *Store) LatestFirmware(ctx context.Context, board, channel string) (Firmware, bool, error) {
	q := `SELECT ` + firmwareCols + ` FROM firmware WHERE board = ? AND channel = ? ORDER BY id DESC LIMIT 1`
	args := []any{board, ChannelStable}
	if channel == ChannelTest {
		q = `SELECT ` + firmwareCols + ` FROM firmware WHERE board = ? AND channel IN ('stable','test') ORDER BY id DESC LIMIT 1`
		args = []any{board}
	}
	f, err := scanFirmware(s.db.QueryRowContext(ctx, q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return Firmware{}, false, nil
	}
	if err != nil {
		return Firmware{}, false, err
	}
	return f, true, nil
}

// FirmwareData returns one image with its bytes.
func (s *Store) FirmwareData(ctx context.Context, id int64) (Firmware, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+firmwareCols+`, data FROM firmware WHERE id = ?`, id)
	var f Firmware
	var created int64
	err := row.Scan(&f.ID, &f.Board, &f.Channel, &f.Version, &f.Project, &f.Chip, &f.Size, &f.SHA256, &f.Notes, &created, &f.Data)
	if errors.Is(err, sql.ErrNoRows) {
		return Firmware{}, ErrNotFound
	}
	f.CreatedAt = time.Unix(created, 0).UTC()
	return f, err
}

// ListFirmware lists every image, newest first, without data.
func (s *Store) ListFirmware(ctx context.Context) ([]Firmware, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+firmwareCols+` FROM firmware ORDER BY board, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Firmware
	for rows.Next() {
		f, err := scanFirmware(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// DeleteFirmware removes one image.
func (s *Store) DeleteFirmware(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM firmware WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// PromoteFirmware copies a test image to the stable channel.
func (s *Store) PromoteFirmware(ctx context.Context, id int64) (Firmware, error) {
	f, err := s.FirmwareData(ctx, id)
	if err != nil {
		return Firmware{}, err
	}
	if f.Channel == ChannelStable {
		return Firmware{}, errors.New("already on the stable channel")
	}
	f.ID, f.Channel, f.CreatedAt = 0, ChannelStable, time.Time{}
	return s.AddFirmware(ctx, f)
}

// RecordDevice keeps a panel's latest report. A panel with an id has one row, updated
// in place (and moved to the frame it reports with) whatever frame it used before;
// its channel setting is kept. Reports without an id keep one row per frame.
func (s *Store) RecordDevice(ctx context.Context, d FirmwareDevice) error {
	if d.SeenAt.IsZero() {
		d.SeenAt = time.Now()
	}
	const update = ` DO UPDATE SET frame_id = excluded.frame_id, version = excluded.version, slot = excluded.slot,
			state = excluded.state, channel = excluded.channel, offered = excluded.offered, seen_at = excluded.seen_at`
	conflict := ` ON CONFLICT (frame_id, board, device)`
	if d.Device != "" {
		conflict = ` ON CONFLICT (board, device) WHERE device <> ''`
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO firmware_devices (frame_id, board, device, version, slot, state, channel, offered, seen_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`+conflict+update,
		d.FrameID, d.Board, d.Device, d.Version, d.Slot, d.State, d.Channel, d.Offered, d.SeenAt.Unix())
	return err
}

// DeleteDeviceRow removes the report row of a panel without an id (older firmware or
// checks that sent none). Rows of panels with an id are not removed this way.
func (s *Store) DeleteDeviceRow(ctx context.Context, frameID, board string) error {
	return s.mustAffect(s.db.ExecContext(ctx, `DELETE FROM firmware_devices WHERE frame_id = ? AND board = ? AND device = ''`, frameID, board))
}

// MoveDeviceFrame points a panel's report row at another frame (after its paired
// token is moved); its channel setting is kept.
func (s *Store) MoveDeviceFrame(ctx context.Context, board, device, frameID string) error {
	if device == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE firmware_devices SET frame_id = ? WHERE board = ? AND device = ?`, frameID, board, device)
	return err
}

// DeviceChannelOverride returns the channel set for one panel in /admin/firmware
// ("" = Default, or when the panel has never reported). A blank device id (reports
// without a panel id share one placeholder row) never has an override.
func (s *Store) DeviceChannelOverride(ctx context.Context, board, device string) (string, error) {
	if device == "" {
		return "", nil
	}
	var c string
	err := s.db.QueryRowContext(ctx, `SELECT channel_override FROM firmware_devices WHERE board = ? AND device = ?`,
		board, device).Scan(&c)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !ValidChannel(c) {
		return "", nil
	}
	return c, nil
}

// SetDeviceChannelOverride sets (or with "" clears) the channel galah uses for one panel,
// whatever channel the panel itself reports. Only a panel that has reported can be set.
func (s *Store) SetDeviceChannelOverride(ctx context.Context, board, device, channel string) error {
	device = strings.ToLower(strings.TrimSpace(device))
	if device == "" {
		return errors.New("a panel id is required")
	}
	if !ValidChannelOverride(channel) {
		return fmt.Errorf("unknown channel %q", channel)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE firmware_devices SET channel_override = ? WHERE board = ? AND device = ?`,
		channel, board, device)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// FirmwareDevices lists every panel's last report, most recent first.
func (s *Store) FirmwareDevices(ctx context.Context) ([]FirmwareDevice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT frame_id, board, device, version, slot, state, channel, offered, seen_at, channel_override
		FROM firmware_devices ORDER BY seen_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FirmwareDevice
	for rows.Next() {
		var d FirmwareDevice
		var seen int64
		if err := rows.Scan(&d.FrameID, &d.Board, &d.Device, &d.Version, &d.Slot, &d.State, &d.Channel, &d.Offered, &seen, &d.ChannelOverride); err != nil {
			return nil, err
		}
		d.SeenAt = time.Unix(seen, 0).UTC()
		out = append(out, d)
	}
	return out, rows.Err()
}
