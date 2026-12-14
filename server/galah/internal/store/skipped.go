package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// skipped_media records every image or video message that galah saw but did not store,
// with the download fields (slim proto) where it has them, so a later manual retry can
// try the normal CDN download again. View-once media is recorded as metadata only.
const schemaSkipped = `
CREATE TABLE IF NOT EXISTS skipped_media (
	id          TEXT PRIMARY KEY,
	chat_jid    TEXT NOT NULL,
	msg_id      TEXT NOT NULL,
	sender_jid  TEXT NOT NULL DEFAULT '',
	sender_name TEXT NOT NULL DEFAULT '',
	taken_at    INTEGER NOT NULL,
	media_type  TEXT NOT NULL,
	reason      TEXT NOT NULL,
	attempts    INTEGER NOT NULL DEFAULT 0,
	last_error  TEXT NOT NULL DEFAULT '',
	media       BLOB,
	seen_via    TEXT NOT NULL DEFAULT '',
	state       TEXT NOT NULL DEFAULT 'open',
	resolved_at INTEGER NOT NULL DEFAULT 0,
	created_at  INTEGER NOT NULL,
	updated_at  INTEGER NOT NULL,
	UNIQUE (chat_jid, msg_id)
);
CREATE INDEX IF NOT EXISTS skipped_media_chat_idx ON skipped_media (chat_jid, state);
`

// Media types recorded.
const (
	MediaImage   = "image"
	MediaVideo   = "video"
	MediaSticker = "sticker"
)

// Reasons a media message was not stored.
const (
	SkipViewOnce    = "view_once" // never downloaded, metadata only
	SkipForwarded   = "forwarded" // skipped because "skip forwarded" is on
	SkipOversize    = "oversize"  // larger than the size cap
	SkipSticker     = "sticker"   // stickers are not photos
	SkipExpired     = "expired"   // WhatsApp no longer serves it (404/410/403)
	SkipDownload    = "download_error"
	SkipIngest      = "ingest_error" // downloaded but could not be stored (e.g. undecodable)
	SkipGaveUp      = "gave_up"      // transient errors until the retry limit
	SkipUnavailable = "unavailable"  // other permanent failure (no URL, bad hash, corrupt record)
)

// States of a skipped record.
const (
	SkippedOpen      = "open"      // still not stored
	SkippedRecovered = "recovered" // a later retry stored it
)

// Skipped is one media message that was not stored.
type Skipped struct {
	ID         string
	ChatJID    string
	MsgID      string
	SenderJID  string
	SenderName string
	TakenAt    time.Time
	MediaType  string
	Reason     string
	Attempts   int
	LastError  string
	Media      []byte // slim download fields; empty when none were kept
	SeenVia    string // live, history, backfill, archive, migration
	LivePhoto  bool   // the motion part of a live photo
	Account    string // linked account that saw it ("" = unknown, recorded before multi-account)
	State      string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// HasKeys reports whether the record still holds download fields, so a retry is possible.
func (k Skipped) HasKeys() bool { return len(k.Media) > 0 && k.Reason != SkipViewOnce }

// Retryable reports whether the manual retry may try this record.
func (k Skipped) Retryable() bool { return k.State == SkippedOpen && k.HasKeys() }

const skippedCols = "id, chat_jid, msg_id, sender_jid, sender_name, taken_at, media_type, reason, attempts, last_error, COALESCE(media, x''), seen_via, state, created_at, updated_at, live_photo, account_jid"

func scanSkipped(sc interface{ Scan(...any) error }) (Skipped, error) {
	var k Skipped
	var live int
	var taken, created, updated int64
	err := sc.Scan(&k.ID, &k.ChatJID, &k.MsgID, &k.SenderJID, &k.SenderName, &taken, &k.MediaType, &k.Reason, &k.Attempts,
		&k.LastError, &k.Media, &k.SeenVia, &k.State, &created, &updated, &live, &k.Account)
	k.LivePhoto = live != 0
	k.TakenAt, k.CreatedAt, k.UpdatedAt = time.Unix(taken, 0).UTC(), time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return k, err
}

// RecordSkipped adds or refreshes the record of a message that was not stored. A record
// that was already recovered stays recovered. View-once records never keep media.
func (s *Store) RecordSkipped(ctx context.Context, k Skipped) error {
	if k.Reason == SkipViewOnce {
		k.Media = nil
	}
	if k.ID == "" {
		k.ID = NewID()
	}
	now := time.Now().Unix()
	if k.TakenAt.IsZero() {
		k.TakenAt = time.Now()
	}
	var media any
	if len(k.Media) > 0 {
		media = k.Media
	}
	defer func() {
		if k.LivePhoto {
			_, _ = s.db.ExecContext(ctx, "UPDATE skipped_media SET live_photo = 1 WHERE chat_jid = ? AND msg_id = ?", k.ChatJID, k.MsgID)
		}
	}()
	_, err := s.db.ExecContext(ctx, "INSERT INTO skipped_media (id, chat_jid, msg_id, sender_jid, sender_name, taken_at, media_type, reason, attempts, last_error, media, seen_via, state, created_at, updated_at, account_jid, first_failed_at)VALUES (?,?,?,?,?,?,?,?,?,?,?,?, 'open', ?, ?, ?, CASE WHEN ? IN ('expired', 'download_error', 'gave_up', 'ingest_error', 'unavailable') THEN ? ELSE 0 END)ON CONFLICT (chat_jid, msg_id) DO UPDATE SET  reason = CASE WHEN skipped_media.state = 'recovered' THEN skipped_media.reason ELSE excluded.reason END,  attempts = MAX(skipped_media.attempts, excluded.attempts),  last_error = CASE WHEN excluded.last_error <> '' THEN excluded.last_error ELSE skipped_media.last_error END,  media = CASE WHEN skipped_media.reason = 'view_once' OR excluded.reason = 'view_once' THEN NULL ELSE COALESCE(skipped_media.media, excluded.media) END,  sender_name = CASE WHEN skipped_media.sender_name = '' THEN excluded.sender_name ELSE skipped_media.sender_name END,  account_jid = CASE WHEN skipped_media.account_jid = '' THEN excluded.account_jid ELSE skipped_media.account_jid END,  first_failed_at = CASE WHEN skipped_media.first_failed_at = 0 AND excluded.reason IN ('expired', 'download_error', 'gave_up', 'ingest_error', 'unavailable') AND skipped_media.state <> 'recovered' THEN excluded.created_at ELSE skipped_media.first_failed_at END,  updated_at = excluded.updated_at",
		k.ID, k.ChatJID, k.MsgID, k.SenderJID, k.SenderName, k.TakenAt.Unix(), k.MediaType, k.Reason, k.Attempts, k.LastError, media, k.SeenVia, now, now, k.Account, k.Reason, now)
	return err
}

// migrateFirstFailed adds skipped_media.first_failed_at once and backfills it for records
// that are download failures with created_at, the time the record was first written.
// Later writes never move it: a new record gets it when it is first recorded as a failure,
// and a record first written for another reason (forwarded, say) gets it the first time it
// turns into a failure.
func (s *Store) migrateFirstFailed(ctx context.Context) error {
	has, err := s.hasColumn(ctx, "skipped_media", "first_failed_at")
	if err != nil || has {
		return err
	}
	if err := s.addColumn(ctx, "skipped_media", "first_failed_at", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE skipped_media SET first_failed_at = created_at WHERE first_failed_at = 0 AND reason IN ('expired', 'download_error', 'gave_up', 'ingest_error', 'unavailable')")
	return err
}

// MarkSkippedRecovered notes that a message was stored after all (a retry, or it arrived
// again). It does nothing when there is no open record.
func (s *Store) MarkSkippedRecovered(ctx context.Context, chatJID, msgID string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE skipped_media SET state = ?, resolved_at = ?, media = NULL, updated_at = ? WHERE chat_jid = ? AND msg_id = ? AND state = ?",
		SkippedRecovered, time.Now().Unix(), time.Now().Unix(), chatJID, msgID, SkippedOpen)
	return err
}

// SkippedAttempt records a failed retry.
func (s *Store) SkippedAttempt(ctx context.Context, id, reason, lastErr string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE skipped_media SET attempts = attempts + 1, reason = ?, last_error = ?, first_failed_at = CASE WHEN first_failed_at = 0 AND ? IN ('expired', 'download_error', 'gave_up', 'ingest_error', 'unavailable') THEN ? ELSE first_failed_at END, updated_at = ? WHERE id = ?",
		reason, lastErr, reason, time.Now().Unix(), time.Now().Unix(), id)
	return err
}

// SkippedFilter narrows a listing. Empty fields mean "any".
type SkippedFilter struct {
	Chat    string
	Reason  string
	State   string // "" = open only, "all" = everything
	IDs     []string
	Account string // linked account that saw it
}

func (f SkippedFilter) where() (string, []any) {
	var cond []string
	var args []any
	switch f.State {
	case "all":
	case "":
		cond = append(cond, "state = ?")
		args = append(args, SkippedOpen)
	default:
		cond = append(cond, "state = ?")
		args = append(args, f.State)
	}
	if f.Chat != "" {
		cond = append(cond, "chat_jid = ?")
		args = append(args, f.Chat)
	}
	if f.Account != "" {
		cond = append(cond, "account_jid = ?")
		args = append(args, f.Account)
	}
	if f.Reason != "" {
		cond = append(cond, "reason = ?")
		args = append(args, f.Reason)
	}
	if len(f.IDs) > 0 {
		cond = append(cond, "id IN (?"+strings.Repeat(",?", len(f.IDs)-1)+")")
		for _, id := range f.IDs {
			args = append(args, id)
		}
	}
	if len(cond) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(cond, " AND "), args
}

// ListSkipped lists records, newest message first.
func (s *Store) ListSkipped(ctx context.Context, f SkippedFilter) ([]Skipped, error) {
	w, args := f.where()
	rows, err := s.db.QueryContext(ctx, "SELECT "+skippedCols+" FROM skipped_media"+w+" ORDER BY taken_at DESC, id DESC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Skipped
	for rows.Next() {
		k, err := scanSkipped(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// SkippedByID fetches one record.
func (s *Store) SkippedByID(ctx context.Context, id string) (Skipped, error) {
	k, err := scanSkipped(s.db.QueryRowContext(ctx, "SELECT "+skippedCols+" FROM skipped_media WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return k, ErrNotFound
	}
	return k, err
}

// SkippedCounts counts open records per chat.
func (s *Store) SkippedCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT chat_jid, COUNT(*) FROM skipped_media WHERE state = ? GROUP BY chat_jid", SkippedOpen)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var j string
		var n int
		if err := rows.Scan(&j, &n); err != nil {
			return nil, err
		}
		out[j] = n
	}
	return out, rows.Err()
}

// SkippedReasonCounts counts open records per reason (optionally within one chat).
func (s *Store) SkippedReasonCounts(ctx context.Context, chat string) (map[string]int, error) {
	q := "SELECT reason, COUNT(*) FROM skipped_media WHERE state = ?"
	args := []any{SkippedOpen}
	if chat != "" {
		q += " AND chat_jid = ?"
		args = append(args, chat)
	}
	rows, err := s.db.QueryContext(ctx, q+" GROUP BY reason", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var r string
		var n int
		if err := rows.Scan(&r, &n); err != nil {
			return nil, err
		}
		out[r] = n
	}
	return out, rows.Err()
}

// SkippedChats lists the chats that have records (any state).
func (s *Store) SkippedChats(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT DISTINCT chat_jid FROM skipped_media ORDER BY chat_jid")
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

func classifyBackfill(status, lastErr string) string {
	e := strings.ToLower(lastErr)
	switch {
	case status == BackfillSkipped:
		return SkipForwarded
	case strings.Contains(e, "404") || strings.Contains(e, "410") || strings.Contains(e, "403"):
		return SkipExpired
	case strings.HasPrefix(e, "gave up"):
		return SkipGaveUp
	case strings.HasPrefix(e, "ingest:"):
		return SkipIngest
	}
	return SkipUnavailable
}

func classifyVideo(status, lastErr string) string {
	e := strings.ToLower(lastErr)
	switch {
	case status == VideoOversize:
		return SkipOversize
	case strings.Contains(e, "404") || strings.Contains(e, "410") || strings.Contains(e, "403"):
		return SkipExpired
	case strings.Contains(e, "gave up"):
		return SkipGaveUp
	}
	return SkipUnavailable
}

// backfillSkipped copies media that earlier versions recorded as not stored into
// skipped_media. Those versions dropped the download fields when a row finished, so the
// copied records usually have metadata only. Idempotent.
func (s *Store) backfillSkipped(ctx context.Context) error {
	type row struct {
		chat, msg, sender, name, status, lastErr, mtype string
		taken, attempts                                 int64
		media                                           []byte
	}
	var all []row
	for _, q := range []struct {
		sql   string
		mtype string
		a, b  string
	}{
		{"SELECT group_jid, msg_id, sender_jid, push_name, taken_at, status, attempts, last_error, media FROM pending_media WHERE status IN (?, ?)", MediaImage, BackfillUnavailable, BackfillSkipped},
		{"SELECT chat_jid, msg_id, sender_jid, sender_name, taken_at, status, attempts, last_error, media FROM video_archive WHERE status IN (?, ?)", MediaVideo, VideoUnavailable, VideoOversize},
	} {
		rows, err := s.db.QueryContext(ctx, q.sql, q.a, q.b)
		if err != nil {
			return err
		}
		for rows.Next() {
			r := row{mtype: q.mtype}
			if err := rows.Scan(&r.chat, &r.msg, &r.sender, &r.name, &r.taken, &r.status, &r.attempts, &r.lastErr, &r.media); err != nil {
				rows.Close()
				return err
			}
			all = append(all, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	for _, r := range all {
		reason := classifyBackfill(r.status, r.lastErr)
		if r.mtype == MediaVideo {
			reason = classifyVideo(r.status, r.lastErr)
		}
		var exists int
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM skipped_media WHERE chat_jid = ? AND msg_id = ?", r.chat, r.msg).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			continue
		}
		if err := s.RecordSkipped(ctx, Skipped{ChatJID: r.chat, MsgID: r.msg, SenderJID: r.sender, SenderName: r.name, TakenAt: time.Unix(r.taken, 0),
			MediaType: r.mtype, Reason: reason, Attempts: int(r.attempts), LastError: r.lastErr, Media: r.media, SeenVia: "migration"}); err != nil {
			return err
		}
	}
	return nil
}

// ForwardedSkipped lists a group's open "forwarded" not-downloaded records that still
// hold their download fields.
func (s *Store) ForwardedSkipped(ctx context.Context, chat string) ([]Skipped, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+skippedCols+" FROM skipped_media WHERE chat_jid = ? AND state = ? AND reason = ? AND COALESCE(length(media), 0) > 0 ORDER BY taken_at",
		chat, SkippedOpen, SkipForwarded)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Skipped
	for rows.Next() {
		k, err := scanSkipped(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// RequeuePendingImage puts a skipped image's download fields back into pending_media as
// pending. It reports whether a row was added or reset.
func (s *Store) RequeuePendingImage(ctx context.Context, k Skipped) (bool, error) {
	now := time.Now().Unix()
	res, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO pending_media (group_jid, msg_id, sender_jid, push_name, taken_at, media, status, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?)",
		k.ChatJID, k.MsgID, k.SenderJID, k.SenderName, k.TakenAt.Unix(), k.Media, BackfillPending, now, now)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return true, nil
	}
	// a row finished as skipped earlier: put it back with its download fields
	res, err = s.db.ExecContext(ctx, "UPDATE pending_media SET status = ?, media = ?, attempts = 0, last_error = '', updated_at = ? WHERE group_jid = ? AND msg_id = ? AND status = ?",
		BackfillPending, k.Media, now, k.ChatJID, k.MsgID, BackfillSkipped)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SkippedDuplicate is the state of a skipped record whose message turned out to be a copy
// of a file galah already holds (same photo, or same WhatsApp video file hash).
const SkippedDuplicate = "duplicate"

// MarkSkippedDuplicate resolves an open skipped record as "already saved (duplicate)".
func (s *Store) MarkSkippedDuplicate(ctx context.Context, chatJID, msgID string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE skipped_media SET state = ?, resolved_at = ?, media = NULL, updated_at = ? WHERE chat_jid = ? AND msg_id = ? AND state = ?",
		SkippedDuplicate, time.Now().Unix(), time.Now().Unix(), chatJID, msgID, SkippedOpen)
	return err
}

// ReconcileSkipped resolves open skipped records whose message has since been handled:
// a photo exists for it (stored, or recorded as another source of a photo already held),
// or its video_archive row is archived or a duplicate. Videos that are duplicates get the
// "duplicate" state, everything else "recovered". Idempotent, so it can run at every start.
func (s *Store) ReconcileSkipped(ctx context.Context) (recovered, duplicate int64, err error) {
	now := time.Now().Unix()
	res, err := s.db.ExecContext(ctx, "UPDATE skipped_media SET state = ?, resolved_at = ?, media = NULL, updated_at = ? WHERE state = ? AND media_type = ? AND EXISTS (SELECT 1 FROM video_archive v WHERE v.chat_jid = skipped_media.chat_jid AND v.msg_id = skipped_media.msg_id AND v.status = ?)",
		SkippedDuplicate, now, now, SkippedOpen, MediaVideo, VideoDuplicate)
	if err != nil {
		return 0, 0, err
	}
	duplicate, _ = res.RowsAffected()
	res, err = s.db.ExecContext(ctx, "UPDATE skipped_media SET state = ?, resolved_at = ?, media = NULL, updated_at = ? WHERE state = ? AND (EXISTS (SELECT 1 FROM photo_sources p WHERE p.chat_jid = skipped_media.chat_jid AND p.msg_id = skipped_media.msg_id) OR EXISTS (SELECT 1 FROM video_archive v WHERE v.chat_jid = skipped_media.chat_jid AND v.msg_id = skipped_media.msg_id AND v.status = ?))",
		SkippedRecovered, now, now, SkippedOpen, VideoArchived)
	if err != nil {
		return 0, duplicate, err
	}
	recovered, _ = res.RowsAffected()
	return recovered, duplicate, nil
}
