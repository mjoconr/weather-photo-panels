// Package store is galah's metadata database (pure-Go SQLite via modernc.org/sqlite).
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// Setting keys.
const (
	SettingDeviceToken   = "device_token"
	SettingNightStart    = "night_start"
	SettingNightEnd      = "night_end"
	SettingSlideSeconds  = "slide_seconds"
	SettingSkipForwarded = "skip_forwarded"
)

// DSN builds a modernc.org/sqlite DSN with foreign keys, WAL and a busy timeout.
// It is shared with the whatsmeow session store so both databases behave the same.
func DSN(path string) string {
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(NORMAL)")
	return "file:" + path + "?" + q.Encode()
}

// Store wraps the galah SQLite database.
type Store struct {
	db *sql.DB
}

// Photo is one row of the photos table.
type Photo struct {
	ID         string
	MsgID      string // WhatsApp message id ("" for manual uploads)
	OrigSHA256 string // sha256 of the raw original (dedupe key)
	SHA256     string // sha256 of the rendered 800x1280 JPEG
	Bytes      int64  // size of the rendered JPEG
	Source     string // "whatsapp" or "upload"
	Sender     string
	Caption    string
	GroupJID   string
	GroupName  string
	OrigExt    string
	TakenAt    time.Time
	CreatedAt  time.Time
	Hidden     bool

	// perceptual fingerprint and duplicate bookkeeping
	HasSig   bool
	Sig      Signature
	DupOf    string // photo this may duplicate ("" = none)
	DupDist  int    // Hamming distance to DupOf
	DupState string // "" | possible | kept | merged

	// Used only by InsertPhoto, to record the photo's first source (see photo_sources).
	SenderJID  string
	ChatType   string // group | direct | upload; derived when empty
	AccountJID string // linked WhatsApp account that received it
	FileSHA256 string // WhatsApp media hash (hex)
}

// WatchedGroup is a WhatsApp group the listener may ingest from.
type WatchedGroup struct {
	JID              string
	Name             string
	Enabled          bool
	IncludeForwarded bool // keep forwarded photos and videos of this group
}

// PhotoFilter selects photos for listing.
type PhotoFilter string

const (
	FilterVisible PhotoFilter = "visible"
	FilterHidden  PhotoFilter = "hidden"
	FilterAll     PhotoFilter = "all"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// Open opens (creating if needed) the database at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

const schema = `
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS watched_groups (
	jid     TEXT PRIMARY KEY,
	name    TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS photos (
	id           TEXT PRIMARY KEY,
	msg_id       TEXT,
	orig_sha256  TEXT NOT NULL UNIQUE,
	sha256       TEXT NOT NULL,
	bytes        INTEGER NOT NULL,
	source       TEXT NOT NULL,
	sender       TEXT NOT NULL DEFAULT '',
	caption      TEXT NOT NULL DEFAULT '',
	group_jid    TEXT NOT NULL DEFAULT '',
	group_name   TEXT NOT NULL DEFAULT '',
	orig_ext     TEXT NOT NULL DEFAULT 'jpg',
	taken_at     INTEGER NOT NULL,
	created_at   INTEGER NOT NULL,
	hidden       INTEGER NOT NULL DEFAULT 0,
	UNIQUE (group_jid, msg_id)
);
CREATE INDEX IF NOT EXISTS photos_taken_idx ON photos (taken_at DESC, created_at DESC);
`

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, schemaBackfill); err != nil {
		return fmt.Errorf("migrate backfill: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, schemaVideos); err != nil {
		return fmt.Errorf("migrate videos: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, schemaSkipped); err != nil {
		return fmt.Errorf("migrate skipped: %w", err)
	}
	// live photos (motion photos): the motion part is archived as a video linked to its still
	for _, c := range [][3]string{{"video_archive", "live_photo", "INTEGER NOT NULL DEFAULT 0"}, {"video_archive", "parent_msg_id", "TEXT NOT NULL DEFAULT ''"}, {"skipped_media", "live_photo", "INTEGER NOT NULL DEFAULT 0"}} {
		if err := s.addColumn(ctx, c[0], c[1], c[2]); err != nil {
			return fmt.Errorf("migrate %s.%s: %w", c[0], c[1], err)
		}
	}
	if err := s.backfillSkipped(ctx); err != nil {
		return fmt.Errorf("migrate skipped records: %w", err)
	}
	if err := s.migrateForwarded(ctx); err != nil {
		return fmt.Errorf("migrate forwarded: %w", err)
	}
	if err := s.migrateFrames(ctx); err != nil {
		return err
	}
	if rec, dup, err := s.ReconcileSkipped(ctx); err != nil {
		return fmt.Errorf("reconcile skipped records: %w", err)
	} else if rec+dup > 0 {
		log.Printf("store: resolved %d not-downloaded record(s) that were already stored and %d that were duplicates", rec, dup)
	}
	return nil
}

// NewID returns a random 16-hex-char photo id.
func NewID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// ---- settings ----

// Setting returns the value for key, or def if unset.
func (s *Store) Setting(ctx context.Context, key, def string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return def, nil
	}
	return v, err
}

// SetSetting upserts a setting.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// EnsureDefaults creates the device token and default settings on first boot.
func (s *Store) EnsureDefaults(ctx context.Context) error {
	if err := s.ensureDefaults(ctx); err != nil {
		return err
	}
	return s.ensureFirstFrame(ctx)
}

func (s *Store) ensureDefaults(ctx context.Context) error {
	if tok, err := s.Setting(ctx, SettingDeviceToken, ""); err != nil {
		return err
	} else if tok == "" {
		if _, err := s.RegenerateToken(ctx); err != nil {
			return err
		}
	}
	defaults := map[string]string{
		SettingNightStart:    "21:00",
		SettingNightEnd:      "06:00",
		SettingSlideSeconds:  "30",
		SettingSkipForwarded: "true",
	}
	for k, v := range defaults {
		_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO settings (key, value) VALUES (?, ?)`, k, v)
		if err != nil {
			return err
		}
	}
	return nil
}

// RegenerateToken creates and stores a fresh 32-byte random hex device token.
func (s *Store) RegenerateToken(ctx context.Context) (string, error) {
	if f, ok := s.FirstFrame(ctx); ok {
		return s.RegenerateFrameToken(ctx, f.ID)
	}
	tok := newToken()
	return tok, s.SetSetting(ctx, SettingDeviceToken, tok)
}

// DeviceToken returns the current bearer token.
func (s *Store) DeviceToken(ctx context.Context) (string, error) {
	if f, ok := s.FirstFrame(ctx); ok {
		return f.Token, nil
	}
	return s.Setting(ctx, SettingDeviceToken, "")
}

// SkipForwarded reports whether forwarded WhatsApp images are skipped (default true).
func (s *Store) SkipForwarded(ctx context.Context) bool {
	v, _ := s.Setting(ctx, SettingSkipForwarded, "true")
	b, err := strconv.ParseBool(v)
	return err != nil || b
}

// SlideSeconds returns the slideshow interval (default 30).
func (s *Store) SlideSeconds(ctx context.Context) int {
	v, _ := s.Setting(ctx, SettingSlideSeconds, "30")
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 30
	}
	return n
}

// ---- watched groups ----

// UpsertGroup inserts or updates a watched group.
func (s *Store) UpsertGroup(ctx context.Context, g WatchedGroup) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO watched_groups (jid, name, enabled, include_forwarded) VALUES (?, ?, ?, ?)
ON CONFLICT(jid) DO UPDATE SET name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE watched_groups.name END,
                               enabled = excluded.enabled`, g.JID, g.Name, b2i(g.Enabled), b2i(!s.SkipForwarded(ctx)))
	return err
}

// SetGroupName updates only the cached name of a known group.
func (s *Store) SetGroupName(ctx context.Context, jid, name string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE watched_groups SET name = ? WHERE jid = ?`, name, jid)
	return err
}

// Groups lists every known group, sorted by name.
func (s *Store) Groups(ctx context.Context) ([]WatchedGroup, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT jid, name, enabled, include_forwarded FROM watched_groups ORDER BY lower(name), jid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WatchedGroup
	for rows.Next() {
		var g WatchedGroup
		var en, inc int
		if err := rows.Scan(&g.JID, &g.Name, &en, &inc); err != nil {
			return nil, err
		}
		g.Enabled = en != 0
		g.IncludeForwarded = inc != 0
		out = append(out, g)
	}
	return out, rows.Err()
}

// Group returns one group, or ok=false if it has never been seen.
func (s *Store) Group(ctx context.Context, jid string) (g WatchedGroup, ok bool, err error) {
	var en, inc int
	err = s.db.QueryRowContext(ctx, `SELECT jid, name, enabled, include_forwarded FROM watched_groups WHERE jid = ?`, jid).Scan(&g.JID, &g.Name, &en, &inc)
	g.IncludeForwarded = inc != 0
	if errors.Is(err, sql.ErrNoRows) {
		return g, false, nil
	}
	g.Enabled = en != 0
	return g, err == nil, err
}

// GroupEnabled reports whether jid is an explicitly enabled group.
func (s *Store) GroupEnabled(ctx context.Context, jid string) bool {
	g, ok, err := s.Group(ctx, jid)
	return err == nil && ok && g.Enabled
}

// ---- photos ----

const photoCols = `id, COALESCE(msg_id,''), orig_sha256, sha256, bytes, source, sender, caption, group_jid, group_name, orig_ext, taken_at, created_at, hidden, phash IS NOT NULL, COALESCE(phash,0), COALESCE(phash_color,0), dup_of, dup_dist, dup_state`

func scanPhoto(sc interface{ Scan(...any) error }) (Photo, error) {
	var p Photo
	var taken, created int64
	var hidden, hasSig int
	var hash, color int64
	err := sc.Scan(&p.ID, &p.MsgID, &p.OrigSHA256, &p.SHA256, &p.Bytes, &p.Source, &p.Sender, &p.Caption,
		&p.GroupJID, &p.GroupName, &p.OrigExt, &taken, &created, &hidden, &hasSig, &hash, &color, &p.DupOf, &p.DupDist, &p.DupState)
	p.HasSig, p.Sig = hasSig != 0, Signature{Hash: uint64(hash), Color: uint32(color)}
	p.TakenAt = time.Unix(taken, 0).UTC()
	p.CreatedAt = time.Unix(created, 0).UTC()
	p.Hidden = hidden != 0
	return p, err
}

// ErrDuplicate is returned by InsertPhoto when the message id or original hash already exists.
var ErrDuplicate = errors.New("duplicate photo")

// InsertPhoto stores a photo row and its first source in one transaction. It returns
// ErrDuplicate if (group, msg id) or the original's sha256 already exists.
func (s *Store) InsertPhoto(ctx context.Context, p Photo) error {
	if p.ID == "" {
		p.ID = NewID()
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now()
	}
	if p.TakenAt.IsZero() {
		p.TakenAt = p.CreatedAt
	}
	var msg any
	if p.MsgID != "" {
		msg = p.MsgID
	}
	var hash, color any
	if p.HasSig {
		hash, color = int64(p.Sig.Hash), int64(p.Sig.Color)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO photos (id, msg_id, orig_sha256, sha256, bytes, source, sender, caption, group_jid, group_name, orig_ext, taken_at, created_at, hidden, phash, phash_color, dup_of, dup_dist, dup_state)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.ID, msg, p.OrigSHA256, p.SHA256, p.Bytes, p.Source, p.Sender, p.Caption, p.GroupJID, p.GroupName,
		p.OrigExt, p.TakenAt.Unix(), p.CreatedAt.Unix(), b2i(p.Hidden), hash, color, p.DupOf, p.DupDist, p.DupState)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return ErrDuplicate
		}
		return err
	}
	chatType := p.ChatType
	if chatType == "" {
		chatType = ChatTypeFor(p.Source, p.GroupJID)
	}
	if _, err := insertSource(ctx, tx, Source{
		PhotoID: p.ID, ChatJID: p.GroupJID, ChatType: chatType, ChatName: p.GroupName, SenderJID: p.SenderJID, SenderName: p.Sender,
		MsgID: p.MsgID, AccountJID: p.AccountJID, FileSHA256: p.FileSHA256, TakenAt: p.TakenAt, CreatedAt: p.CreatedAt,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// HasMessage reports whether a WhatsApp chat+message id was already ingested - as a photo
// or merged into one as an extra source - whichever linked account received it.
func (s *Store) HasMessage(ctx context.Context, chatJID, msgID string) bool {
	_, ok := s.PhotoByMessage(ctx, chatJID, msgID)
	return ok
}

// HasOriginal reports whether an original with this sha256 already exists.
func (s *Store) HasOriginal(ctx context.Context, sha string) bool {
	_, ok := s.PhotoByOrigSHA(ctx, sha)
	return ok
}

// Photo fetches one photo by id.
func (s *Store) Photo(ctx context.Context, id string) (Photo, error) {
	p, err := scanPhoto(s.db.QueryRowContext(ctx, `SELECT `+photoCols+` FROM photos WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// ListPhotos lists photos newest first. limit <= 0 means no limit.
func (s *Store) ListPhotos(ctx context.Context, f PhotoFilter, limit int) ([]Photo, error) {
	q := `SELECT ` + photoCols + ` FROM photos`
	switch f {
	case FilterHidden:
		q += ` WHERE hidden = 1`
	case FilterAll:
	default:
		q += ` WHERE hidden = 0`
	}
	q += ` ORDER BY taken_at DESC, created_at DESC, id DESC`
	args := []any{}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Photo
	for rows.Next() {
		p, err := scanPhoto(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetHidden hides or restores a photo.
func (s *Store) SetHidden(ctx context.Context, id string, hidden bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE photos SET hidden = ?, dup_state = CASE WHEN ? = 0 AND dup_state = 'merged' THEN 'kept' ELSE dup_state END WHERE id = ?`, b2i(hidden), b2i(hidden), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountPhotos returns visible and hidden counts.
func (s *Store) CountPhotos(ctx context.Context) (visible, hidden int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(hidden=0),0), COALESCE(SUM(hidden=1),0) FROM photos`).Scan(&visible, &hidden)
	return
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---- per-group "include forwarded" ----

// hasColumn reports whether a table has a column.
func (s *Store) hasColumn(ctx context.Context, table, col string) (bool, error) {
	rows, err := s.db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == col {
			return true, nil
		}
	}
	return false, rows.Err()
}

// migrateForwarded adds watched_groups.include_forwarded once and seeds every existing
// group from the old global skip_forwarded setting, so behaviour does not change.
func (s *Store) migrateForwarded(ctx context.Context) error {
	has, err := s.hasColumn(ctx, "watched_groups", "include_forwarded")
	if err != nil || has {
		return err
	}
	if err := s.addColumn(ctx, "watched_groups", "include_forwarded", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	include := 0
	if !s.SkipForwarded(ctx) {
		include = 1
	}
	_, err = s.db.ExecContext(ctx, "UPDATE watched_groups SET include_forwarded = ?", include)
	return err
}

// IncludeForwarded reports whether forwarded photos and videos of a chat are kept. A chat
// without a row yet follows the default for new groups (the old global setting).
func (s *Store) IncludeForwarded(ctx context.Context, jid string) bool {
	var v int
	err := s.db.QueryRowContext(ctx, "SELECT include_forwarded FROM watched_groups WHERE jid = ?", jid).Scan(&v)
	if err != nil {
		return !s.SkipForwarded(ctx)
	}
	return v != 0
}

// SetIncludeForwarded sets the per-group flag. The group row is created if needed, taking
// the default for its forwarded flag first.
func (s *Store) SetIncludeForwarded(ctx context.Context, jid string, include bool) error {
	if err := s.ensureGroupRow(ctx, jid); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, "UPDATE watched_groups SET include_forwarded = ? WHERE jid = ?", b2i(include), jid)
	return err
}

// ensureGroupRow creates an unticked group row with the default forwarded flag if missing.
func (s *Store) ensureGroupRow(ctx context.Context, jid string) error {
	include := 0
	if !s.SkipForwarded(ctx) {
		include = 1
	}
	_, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO watched_groups (jid, name, enabled, include_forwarded) VALUES (?, '', 0, ?)", jid, include)
	return err
}
