package store

import (
	"context"
	"database/sql"
	"time"
)

// History backfill: image messages found in a WhatsApp history sync are parked in
// pending_media until their group is ticked in /admin. Rows are never deleted when they
// finish (the counts are shown in /admin) but their media key is dropped.

const schemaBackfill = `
CREATE TABLE IF NOT EXISTS pending_media (
	group_jid  TEXT NOT NULL,
	msg_id     TEXT NOT NULL,
	sender_jid TEXT NOT NULL DEFAULT '',
	push_name  TEXT NOT NULL DEFAULT '',
	from_me    INTEGER NOT NULL DEFAULT 0,
	taken_at   INTEGER NOT NULL,
	media      BLOB,
	status     TEXT NOT NULL DEFAULT 'pending',
	attempts   INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (group_jid, msg_id)
);
CREATE INDEX IF NOT EXISTS pending_media_group_idx ON pending_media (group_jid, status, taken_at);
`

// Backfill row states.
const (
	BackfillPending     = "pending"     // waiting for the group to be ticked / for a download
	BackfillImported    = "imported"    // downloaded and stored as a photo
	BackfillUnavailable = "unavailable" // permanently gone (404/410 etc.) or out of retries
	BackfillDuplicate   = "duplicate"   // already ingested live, or identical bytes already stored
	BackfillSkipped     = "skipped"     // filtered out at processing time (e.g. forwarded)
)

// PendingMedia is one candidate image from a history sync. Media is the serialized
// waE2E.ImageMessage (just the download fields, caption and forward flags).
type PendingMedia struct {
	GroupJID  string
	MsgID     string
	SenderJID string
	PushName  string
	FromMe    bool
	TakenAt   time.Time // original message timestamp
	Media     []byte
	Attempts  int
	CreatedAt time.Time // zero = now
	Account   string    // linked account whose history sync delivered it ("" = unknown)
}

// BackfillCounts summarises one group's backfill rows.
type BackfillCounts struct {
	Pending     int
	Imported    int
	Unavailable int
	Duplicate   int
}

// Any reports whether there is anything to show.
func (c BackfillCounts) Any() bool {
	return c.Pending+c.Imported+c.Unavailable+c.Duplicate > 0
}

// AddPending stores a candidate. It returns false if (group, message id) is already known.
func (s *Store) AddPending(ctx context.Context, p PendingMedia) (bool, error) {
	now := time.Now()
	created := p.CreatedAt
	if created.IsZero() {
		created = now
	}
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO pending_media
(group_jid, msg_id, sender_jid, push_name, from_me, taken_at, media, status, attempts, created_at, updated_at, account_jid)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.GroupJID, p.MsgID, p.SenderJID, p.PushName, b2i(p.FromMe), p.TakenAt.Unix(), p.Media, BackfillPending,
		p.Attempts, created.Unix(), now.Unix(), p.Account)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// PendingForGroup returns the group's pending rows, oldest message first.
func (s *Store) PendingForGroup(ctx context.Context, groupJID string) ([]PendingMedia, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT group_jid, msg_id, sender_jid, push_name, from_me, taken_at, COALESCE(media, x''), attempts, created_at, account_jid
FROM pending_media WHERE group_jid = ? AND status = ? ORDER BY taken_at ASC, msg_id ASC`, groupJID, BackfillPending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingMedia
	for rows.Next() {
		var p PendingMedia
		var from int
		var taken, created int64
		if err := rows.Scan(&p.GroupJID, &p.MsgID, &p.SenderJID, &p.PushName, &from, &taken, &p.Media, &p.Attempts, &created, &p.Account); err != nil {
			return nil, err
		}
		p.FromMe = from != 0
		p.TakenAt = time.Unix(taken, 0).UTC()
		p.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, p)
	}
	return out, rows.Err()
}

// PendingEnabledGroups lists ticked groups that still have pending rows.
func (s *Store) PendingEnabledGroups(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT p.group_jid FROM pending_media p
WHERE p.group_jid IN (SELECT jid FROM watched_groups WHERE enabled = 1) AND p.status = ? ORDER BY p.group_jid`, BackfillPending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var j string
		if err := rows.Scan(&j); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// FinishPending moves a row to a final status and drops its media key.
func (s *Store) FinishPending(ctx context.Context, groupJID, msgID, status, lastErr string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE pending_media SET status = ?, media = NULL, last_error = ?, updated_at = ?
WHERE group_jid = ? AND msg_id = ?`, status, lastErr, time.Now().Unix(), groupJID, msgID)
	return err
}

// BumpPending records one failed (non-permanent) attempt and returns the new count.
func (s *Store) BumpPending(ctx context.Context, groupJID, msgID, lastErr string) (int, error) {
	if _, err := s.db.ExecContext(ctx, `UPDATE pending_media SET attempts = attempts + 1, last_error = ?, updated_at = ?
WHERE group_jid = ? AND msg_id = ?`, lastErr, time.Now().Unix(), groupJID, msgID); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT attempts FROM pending_media WHERE group_jid = ? AND msg_id = ?`, groupJID, msgID).Scan(&n)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return n, err
}

// BackfillCounts returns per-group counts keyed by group JID.
func (s *Store) BackfillCounts(ctx context.Context) (map[string]BackfillCounts, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT group_jid, status, COUNT(*) FROM pending_media GROUP BY group_jid, status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]BackfillCounts{}
	for rows.Next() {
		var jid, status string
		var n int
		if err := rows.Scan(&jid, &status, &n); err != nil {
			return nil, err
		}
		c := out[jid]
		switch status {
		case BackfillPending:
			c.Pending = n
		case BackfillImported:
			c.Imported = n
		case BackfillUnavailable:
			c.Unavailable = n
		case BackfillDuplicate:
			c.Duplicate = n
		}
		out[jid] = c
	}
	return out, rows.Err()
}

// PurgePending deletes pending rows captured before cutoff whose group is not ticked.
// Finished rows (imported/unavailable/...) are kept for the /admin counts.
func (s *Store) PurgePending(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM pending_media WHERE status = ? AND created_at < ?
AND group_jid NOT IN (SELECT jid FROM watched_groups WHERE enabled = 1)`, BackfillPending, cutoff.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
