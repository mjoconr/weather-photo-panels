package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// The video archive keeps the original files of WhatsApp videos posted in ticked chats,
// plus a row describing each one. Archived videos are not frame photos.
const schemaVideos = `
CREATE TABLE IF NOT EXISTS video_archive (
	id            TEXT PRIMARY KEY,
	chat_jid      TEXT NOT NULL,
	msg_id        TEXT NOT NULL,
	sender_jid    TEXT NOT NULL DEFAULT '',
	sender_name   TEXT NOT NULL DEFAULT '',
	from_me       INTEGER NOT NULL DEFAULT 0,
	account_jid   TEXT NOT NULL DEFAULT '',
	caption       TEXT NOT NULL DEFAULT '',
	taken_at      INTEGER NOT NULL,
	file_sha256   TEXT NOT NULL DEFAULT '',
	mimetype      TEXT NOT NULL DEFAULT '',
	size          INTEGER NOT NULL DEFAULT 0,
	seconds       INTEGER NOT NULL DEFAULT 0,
	width         INTEGER NOT NULL DEFAULT 0,
	height        INTEGER NOT NULL DEFAULT 0,
	thumbnail     BLOB,
	media         BLOB,
	status        TEXT NOT NULL DEFAULT 'pending',
	attempts      INTEGER NOT NULL DEFAULT 0,
	next_attempt  INTEGER NOT NULL DEFAULT 0,
	last_error    TEXT NOT NULL DEFAULT '',
	path          TEXT NOT NULL DEFAULT '',
	stored_sha256 TEXT NOT NULL DEFAULT '',
	stored_bytes  INTEGER NOT NULL DEFAULT 0,
	created_at    INTEGER NOT NULL,
	updated_at    INTEGER NOT NULL,
	UNIQUE (chat_jid, msg_id)
);
CREATE INDEX IF NOT EXISTS video_archive_status_idx ON video_archive (status, next_attempt);
CREATE INDEX IF NOT EXISTS video_archive_file_idx ON video_archive (file_sha256) WHERE file_sha256 <> '';
`

// Video row states.
const (
	VideoPending     = "pending"     // waiting for a download (or a retry)
	VideoArchived    = "archived"    // the original is on disk
	VideoDuplicate   = "duplicate"   // same WhatsApp file hash as an archived video: shares its file
	VideoOversize    = "oversize"    // over the size cap: never downloaded
	VideoUnavailable = "unavailable" // media expired / permanently failing
)

// Video is one archived (or about to be archived) WhatsApp video.
type Video struct {
	ID          string
	ChatJID     string
	MsgID       string
	SenderJID   string
	SenderName  string
	FromMe      bool
	AccountJID  string
	Caption     string
	TakenAt     time.Time
	FileSHA256  string // WhatsApp's hash of the media (hex), from the message
	Mimetype    string
	Size        int64 // size announced by the message
	Seconds     int
	Width       int
	Height      int
	Thumbnail   []byte // the message's JPEGThumbnail
	Media       []byte // serialized download fields, dropped once the row is final
	Status      string
	Attempts    int
	NextAttempt time.Time
	LastError   string
	Path        string // file name under the video directory
	StoredSHA   string // SHA-256 of the stored bytes
	StoredBytes int64
	CreatedAt   time.Time
	LivePhoto   bool   // the motion part of a live photo
	ParentMsgID string // message id of the still it belongs to
}

const videoCols = `id, chat_jid, msg_id, sender_jid, sender_name, from_me, account_jid, caption, taken_at, file_sha256, mimetype, size, seconds, width, height,
COALESCE(thumbnail, x''), COALESCE(media, x''), status, attempts, next_attempt, last_error, path, stored_sha256, stored_bytes, created_at, live_photo, parent_msg_id`

func scanVideo(sc interface{ Scan(...any) error }) (Video, error) {
	var v Video
	var from, live int
	var taken, next, created int64
	err := sc.Scan(&v.ID, &v.ChatJID, &v.MsgID, &v.SenderJID, &v.SenderName, &from, &v.AccountJID, &v.Caption, &taken, &v.FileSHA256, &v.Mimetype,
		&v.Size, &v.Seconds, &v.Width, &v.Height, &v.Thumbnail, &v.Media, &v.Status, &v.Attempts, &next, &v.LastError, &v.Path, &v.StoredSHA, &v.StoredBytes, &created, &live, &v.ParentMsgID)
	v.LivePhoto = live != 0
	v.FromMe = from != 0
	v.TakenAt, v.NextAttempt, v.CreatedAt = time.Unix(taken, 0).UTC(), time.Unix(next, 0).UTC(), time.Unix(created, 0).UTC()
	return v, err
}

// AddVideo records a video seen in a chat. It returns false (and stores nothing) when
// that chat + message id is already known, whichever account saw it.
func (s *Store) AddVideo(ctx context.Context, v Video) (bool, error) {
	if v.ID == "" {
		v.ID = NewID()
	}
	if v.Status == "" {
		v.Status = VideoPending
	}
	now := time.Now()
	if v.CreatedAt.IsZero() {
		v.CreatedAt = now
	}
	if v.TakenAt.IsZero() {
		v.TakenAt = v.CreatedAt
	}
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO video_archive
(id, chat_jid, msg_id, sender_jid, sender_name, from_me, account_jid, caption, taken_at, file_sha256, mimetype, size, seconds, width, height, thumbnail, media, status, attempts, next_attempt, last_error, created_at, updated_at, live_photo, parent_msg_id)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,0,?,?,?,?,?)`,
		v.ID, v.ChatJID, v.MsgID, v.SenderJID, v.SenderName, b2i(v.FromMe), v.AccountJID, v.Caption, v.TakenAt.Unix(), strings.ToLower(v.FileSHA256), v.Mimetype,
		v.Size, v.Seconds, v.Width, v.Height, v.Thumbnail, v.Media, v.Status, v.LastError, v.CreatedAt.Unix(), now.Unix(), b2i(v.LivePhoto), v.ParentMsgID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// HasVideo reports whether a chat + message id is already in the archive (any state).
func (s *Store) HasVideo(ctx context.Context, chatJID, msgID string) bool {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM video_archive WHERE chat_jid = ? AND msg_id = ?`, chatJID, msgID).Scan(&n)
	return err == nil && n > 0
}

// DueVideos lists pending videos whose retry time has come, in ticked chats only,
// oldest first (the oldest media expires first).
func (s *Store) DueVideos(ctx context.Context, now time.Time, limit int) ([]Video, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+videoCols+` FROM video_archive v
WHERE status = ? AND next_attempt <= ? AND chat_jid IN (SELECT jid FROM watched_groups WHERE enabled = 1)
ORDER BY taken_at ASC, id ASC LIMIT ?`, VideoPending, now.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Video
	for rows.Next() {
		v, err := scanVideo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ArchivedVideoByFileSHA finds an archived video with the given WhatsApp file hash.
func (s *Store) ArchivedVideoByFileSHA(ctx context.Context, sha string) (Video, bool) {
	if sha == "" {
		return Video{}, false
	}
	v, err := scanVideo(s.db.QueryRowContext(ctx, `SELECT `+videoCols+` FROM video_archive WHERE file_sha256 = ? AND status = ? ORDER BY created_at LIMIT 1`, strings.ToLower(sha), VideoArchived))
	if errors.Is(err, sql.ErrNoRows) || err != nil {
		return Video{}, false
	}
	return v, true
}

// Video fetches one row.
func (s *Store) Video(ctx context.Context, id string) (Video, error) {
	v, err := scanVideo(s.db.QueryRowContext(ctx, `SELECT `+videoCols+` FROM video_archive WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrNotFound
	}
	return v, err
}

// VideoByMessage fetches a row by chat + message id.
func (s *Store) VideoByMessage(ctx context.Context, chatJID, msgID string) (Video, error) {
	v, err := scanVideo(s.db.QueryRowContext(ctx, `SELECT `+videoCols+` FROM video_archive WHERE chat_jid = ? AND msg_id = ?`, chatJID, msgID))
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrNotFound
	}
	return v, err
}

// FinishVideo moves a row to a final state and drops its download keys.
func (s *Store) FinishVideo(ctx context.Context, id, status, path, storedSHA string, storedBytes int64, lastErr string) error {
	return s.mustAffect(s.db.ExecContext(ctx, `UPDATE video_archive SET status = ?, media = NULL, path = ?, stored_sha256 = ?, stored_bytes = ?, last_error = ?, updated_at = ? WHERE id = ?`,
		status, path, storedSHA, storedBytes, lastErr, time.Now().Unix(), id))
}

// RetryVideoLater records a failed attempt and schedules the next one; it returns the
// attempt count so far.
func (s *Store) RetryVideoLater(ctx context.Context, id, lastErr string, next time.Time) (int, error) {
	if _, err := s.db.ExecContext(ctx, `UPDATE video_archive SET attempts = attempts + 1, last_error = ?, next_attempt = ?, updated_at = ? WHERE id = ?`,
		lastErr, next.Unix(), time.Now().Unix(), id); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT attempts FROM video_archive WHERE id = ?`, id).Scan(&n)
	return n, err
}

// DeferVideo postpones a row without counting an attempt (for example: disk nearly full).
func (s *Store) DeferVideo(ctx context.Context, id, why string, next time.Time) error {
	return s.mustAffect(s.db.ExecContext(ctx, `UPDATE video_archive SET last_error = ?, next_attempt = ?, updated_at = ? WHERE id = ?`, why, next.Unix(), time.Now().Unix(), id))
}

// PurgeVideoRows deletes pending rows of chats that are still unticked long after capture.
func (s *Store) PurgeVideoRows(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM video_archive WHERE status = ? AND created_at < ?
AND chat_jid NOT IN (SELECT jid FROM watched_groups WHERE enabled = 1)`, VideoPending, cutoff.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// VideoCounts summarises the archive for the admin UI.
type VideoCounts struct {
	Pending, Archived, Duplicate, Oversize, Unavailable int
	Bytes                                               int64 // disk used by archived files
}

// Any reports whether there is anything to show.
func (c VideoCounts) Any() bool {
	return c.Pending+c.Archived+c.Duplicate+c.Oversize+c.Unavailable > 0
}

// VideoCounts counts rows by state and sums the bytes of distinct stored files.
func (s *Store) VideoCounts(ctx context.Context) (VideoCounts, error) {
	var c VideoCounts
	rows, err := s.db.QueryContext(ctx, `SELECT status, COUNT(*) FROM video_archive GROUP BY status`)
	if err != nil {
		return c, err
	}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			rows.Close()
			return c, err
		}
		switch st {
		case VideoPending:
			c.Pending = n
		case VideoArchived:
			c.Archived = n
		case VideoDuplicate:
			c.Duplicate = n
		case VideoOversize:
			c.Oversize = n
		case VideoUnavailable:
			c.Unavailable = n
		}
	}
	rows.Close()
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(stored_bytes), 0) FROM video_archive WHERE status = ?`, VideoArchived).Scan(&c.Bytes)
	return c, err
}

// VideoCountsByChat is VideoCounts per chat.
func (s *Store) VideoCountsByChat(ctx context.Context) (map[string]VideoCounts, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT chat_jid, status, COUNT(*), COALESCE(SUM(stored_bytes), 0) FROM video_archive GROUP BY chat_jid, status")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]VideoCounts{}
	for rows.Next() {
		var jid, status string
		var n int
		var bytes int64
		if err := rows.Scan(&jid, &status, &n, &bytes); err != nil {
			return nil, err
		}
		c := out[jid]
		switch status {
		case VideoPending:
			c.Pending = n
		case VideoArchived:
			c.Archived, c.Bytes = n, bytes
		case VideoDuplicate:
			c.Duplicate = n
		case VideoOversize:
			c.Oversize = n
		case VideoUnavailable:
			c.Unavailable = n
		}
		out[jid] = c
	}
	return out, rows.Err()
}

// LivePhotoCounts summarises the motion parts of live photos in one chat.
type LivePhotoCounts struct {
	Saved     int // archived (or a repeat of an archived one)
	Waiting   int // queued or waiting for a retry
	NotStored int // oversize or unavailable
}

// LivePhotoCountsByChat counts live-photo motion parts per chat and state.
func (s *Store) LivePhotoCountsByChat(ctx context.Context) (map[string]LivePhotoCounts, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT chat_jid, status, COUNT(*) FROM video_archive WHERE live_photo = 1 GROUP BY chat_jid, status")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]LivePhotoCounts{}
	for rows.Next() {
		var jid, status string
		var n int
		if err := rows.Scan(&jid, &status, &n); err != nil {
			return nil, err
		}
		c := out[jid]
		switch status {
		case VideoArchived, VideoDuplicate:
			c.Saved += n
		case VideoPending:
			c.Waiting += n
		default:
			c.NotStored += n
		}
		out[jid] = c
	}
	return out, rows.Err()
}
