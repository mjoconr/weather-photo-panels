package store

import (
	"context"
	"fmt"
	"time"
)

// Schema version 2 adds sources, perceptual fingerprints and frames. Everything here is
// idempotent: it runs on every start, does nothing once applied, and never drops data, so
// an older galah binary pointed at the migrated database still works (it ignores the new
// columns and tables, and settings.device_token still holds the first frame's token).
const schemaV2 = `
CREATE TABLE IF NOT EXISTS photo_sources (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	photo_id    TEXT NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
	chat_jid    TEXT NOT NULL DEFAULT '',
	chat_type   TEXT NOT NULL DEFAULT 'upload',
	chat_name   TEXT NOT NULL DEFAULT '',
	sender_jid  TEXT NOT NULL DEFAULT '',
	sender_name TEXT NOT NULL DEFAULT '',
	sender_key  TEXT NOT NULL DEFAULT '',
	msg_id      TEXT NOT NULL DEFAULT '',
	account_jid TEXT NOT NULL DEFAULT '',
	file_sha256 TEXT NOT NULL DEFAULT '',
	taken_at    INTEGER NOT NULL,
	created_at  INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS photo_sources_uq ON photo_sources (photo_id, chat_jid, msg_id) WHERE msg_id <> '';
CREATE INDEX IF NOT EXISTS photo_sources_msg_idx ON photo_sources (chat_jid, msg_id);
CREATE INDEX IF NOT EXISTS photo_sources_photo_idx ON photo_sources (photo_id);
CREATE INDEX IF NOT EXISTS photo_sources_sender_idx ON photo_sources (sender_key);
CREATE INDEX IF NOT EXISTS photo_sources_file_idx ON photo_sources (file_sha256) WHERE file_sha256 <> '';

CREATE TABLE IF NOT EXISTS frames (
	id              TEXT PRIMARY KEY,
	name            TEXT NOT NULL,
	token           TEXT NOT NULL UNIQUE,
	created_at      INTEGER NOT NULL,
	all_groups      INTEGER NOT NULL DEFAULT 0,
	include_uploads INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS frame_chats (
	frame_id TEXT NOT NULL REFERENCES frames(id) ON DELETE CASCADE,
	chat_jid TEXT NOT NULL,
	PRIMARY KEY (frame_id, chat_jid)
);
CREATE TABLE IF NOT EXISTS frame_senders (
	frame_id   TEXT NOT NULL REFERENCES frames(id) ON DELETE CASCADE,
	sender_key TEXT NOT NULL,
	PRIMARY KEY (frame_id, sender_key)
);
CREATE TABLE IF NOT EXISTS frame_overrides (
	frame_id TEXT NOT NULL REFERENCES frames(id) ON DELETE CASCADE,
	photo_id TEXT NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
	mode     TEXT NOT NULL CHECK (mode IN ('always','never')),
	PRIMARY KEY (frame_id, photo_id)
);
`

func (s *Store) addColumn(ctx context.Context, table, col, decl string) error {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return err
	}
	has := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == col {
			has = true
		}
	}
	rows.Close()
	if has {
		return nil
	}
	_, err = s.db.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+col+` `+decl)
	return err
}

func (s *Store) migrateFrames(ctx context.Context) error {
	for _, c := range []struct{ col, decl string }{
		{"phash", "INTEGER"},
		{"phash_color", "INTEGER"},
		{"dup_of", "TEXT NOT NULL DEFAULT ''"},
		{"dup_dist", "INTEGER NOT NULL DEFAULT 0"},
		{"dup_state", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.addColumn(ctx, "photos", c.col, c.decl); err != nil {
			return fmt.Errorf("migrate photos.%s: %w", c.col, err)
		}
	}
	if _, err := s.db.ExecContext(ctx, schemaV2); err != nil {
		return fmt.Errorf("migrate v2: %w", err)
	}
	// Every pre-existing photo gets one source rebuilt from the columns it already has.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO photo_sources
(photo_id, chat_jid, chat_type, chat_name, sender_jid, sender_name, sender_key, msg_id, account_jid, file_sha256, taken_at, created_at)
SELECT p.id, p.group_jid,
  CASE WHEN p.source = 'upload' OR p.group_jid = '' THEN 'upload' WHEN p.group_jid LIKE '%@g.us' THEN 'group' ELSE 'direct' END,
  p.group_name, '', p.sender,
  CASE WHEN p.sender <> '' THEN 'name:' || lower(trim(p.sender)) ELSE '' END,
  COALESCE(p.msg_id, ''), '', '', p.taken_at, p.created_at
FROM photos p WHERE NOT EXISTS (SELECT 1 FROM photo_sources s WHERE s.photo_id = p.id)`); err != nil {
		return fmt.Errorf("migrate sources: %w", err)
	}
	return s.ensureFirstFrame(ctx)
}

// ensureFirstFrame turns the single pre-frames device token into the first frame, so
// firmware that already holds that token keeps working untouched. That frame shows every
// ticked group (including ones added later) and manual uploads - exactly what the one
// global feed used to show. With no token yet it waits for EnsureDefaults to create one.
func (s *Store) ensureFirstFrame(ctx context.Context) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM frames`).Scan(&n); err != nil || n > 0 {
		return err
	}
	tok, err := s.Setting(ctx, SettingDeviceToken, "")
	if err != nil || tok == "" {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO frames (id, name, token, created_at, all_groups, include_uploads) VALUES (?,?,?,?,1,1)`,
		NewID(), "Main frame", tok, time.Now().Unix())
	return err
}
