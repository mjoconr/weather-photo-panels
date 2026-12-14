package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// Chat types of a photo source. Only "group" and "upload" are produced today; "direct"
// is reserved so a future direct-chat ingest needs no schema change.
const (
	ChatGroup  = "group"
	ChatDirect = "direct"
	ChatUpload = "upload"
)

// ChatTypeFor derives the chat type from how a photo arrived.
func ChatTypeFor(source, chatJID string) string {
	switch {
	case source == "upload" || chatJID == "":
		return ChatUpload
	case strings.HasSuffix(chatJID, "@g.us"):
		return ChatGroup
	default:
		return ChatDirect
	}
}

// SenderKey is the stable identity frames filter on: the sender's JID, or (when WhatsApp
// gave none) their display name.
func SenderKey(jid, name string) string {
	if jid != "" {
		return jid
	}
	if n := strings.ToLower(strings.TrimSpace(name)); n != "" {
		return "name:" + n
	}
	return ""
}

// Source is one place a photo came from: a chat (group or, later, direct), a sender and a
// WhatsApp message - or a manual upload. A photo can have several (the same picture posted
// in two groups, re-sent, or forwarded); a frame shows it if ANY source matches.
type Source struct {
	ID         int64
	PhotoID    string
	ChatJID    string // "" for manual uploads
	ChatType   string // group | direct | upload
	ChatName   string // chat name at the time of ingest
	SenderJID  string
	SenderName string // push name / display name
	SenderKey  string
	MsgID      string // WhatsApp message id ("" for uploads)
	AccountJID string // which linked WhatsApp account received it
	FileSHA256 string // WhatsApp's media hash (hex), when known
	TakenAt    time.Time
	CreatedAt  time.Time
}

const sourceCols = `id, photo_id, chat_jid, chat_type, chat_name, sender_jid, sender_name, sender_key, msg_id, account_jid, file_sha256, taken_at, created_at`

type execer interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
}

func insertSource(ctx context.Context, x execer, src Source) (bool, error) {
	if src.ChatType == "" {
		src.ChatType = ChatTypeFor("", src.ChatJID)
	}
	if src.SenderKey == "" {
		src.SenderKey = SenderKey(src.SenderJID, src.SenderName)
	}
	if src.CreatedAt.IsZero() {
		src.CreatedAt = time.Now()
	}
	if src.TakenAt.IsZero() {
		src.TakenAt = src.CreatedAt
	}
	res, err := x.ExecContext(ctx, `INSERT OR IGNORE INTO photo_sources
(photo_id, chat_jid, chat_type, chat_name, sender_jid, sender_name, sender_key, msg_id, account_jid, file_sha256, taken_at, created_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, src.PhotoID, src.ChatJID, src.ChatType, src.ChatName, src.SenderJID, src.SenderName,
		src.SenderKey, src.MsgID, src.AccountJID, src.FileSHA256, src.TakenAt.Unix(), src.CreatedAt.Unix())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// AddSource records another origin for an existing photo (no-op when that exact
// chat+message is already recorded for it). Manual uploads never add sources.
func (s *Store) AddSource(ctx context.Context, photoID string, src Source) (bool, error) {
	src.PhotoID = photoID
	if src.ChatType == ChatUpload {
		return false, nil
	}
	return insertSource(ctx, s.db, src)
}

func scanSource(sc interface{ Scan(...any) error }) (Source, error) {
	var x Source
	var taken, created int64
	err := sc.Scan(&x.ID, &x.PhotoID, &x.ChatJID, &x.ChatType, &x.ChatName, &x.SenderJID, &x.SenderName, &x.SenderKey,
		&x.MsgID, &x.AccountJID, &x.FileSHA256, &taken, &created)
	x.TakenAt, x.CreatedAt = time.Unix(taken, 0).UTC(), time.Unix(created, 0).UTC()
	return x, err
}

// Sources lists a photo's sources, oldest first.
func (s *Store) Sources(ctx context.Context, photoID string) ([]Source, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+sourceCols+` FROM photo_sources WHERE photo_id = ? ORDER BY created_at, id`, photoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Source
	for rows.Next() {
		x, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) lookupID(ctx context.Context, q string, args ...any) (string, bool) {
	var id string
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&id)
	return id, err == nil
}

// PhotoByMessage finds the photo a chat+message id was already ingested as, whichever
// linked account received it.
func (s *Store) PhotoByMessage(ctx context.Context, chatJID, msgID string) (string, bool) {
	if chatJID == "" || msgID == "" {
		return "", false
	}
	return s.lookupID(ctx, `SELECT photo_id FROM photo_sources WHERE chat_jid = ? AND msg_id = ? LIMIT 1`, chatJID, msgID)
}

// PhotoByFileSHA finds a photo by WhatsApp's media hash (forwards and re-posts of the same
// media keep it).
func (s *Store) PhotoByFileSHA(ctx context.Context, sha string) (string, bool) {
	if sha == "" {
		return "", false
	}
	return s.lookupID(ctx, `SELECT photo_id FROM photo_sources WHERE file_sha256 = ? LIMIT 1`, sha)
}

// PhotoByOrigSHA finds a photo by the SHA-256 of its original bytes.
func (s *Store) PhotoByOrigSHA(ctx context.Context, sha string) (string, bool) {
	return s.lookupID(ctx, `SELECT id FROM photos WHERE orig_sha256 = ?`, sha)
}

// ChatInfo is a source chat with how many photos came from it.
type ChatInfo struct {
	JID    string
	Name   string
	Type   string
	Photos int
}

// ChatsSeen lists every chat that has photos (uploads excluded), most photos first. The
// name is the most recent one seen.
func (s *Store) ChatsSeen(ctx context.Context) ([]ChatInfo, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT chat_jid, chat_type, COALESCE((SELECT chat_name FROM photo_sources x WHERE x.chat_jid = s.chat_jid AND x.chat_name <> '' ORDER BY x.created_at DESC, x.id DESC LIMIT 1), ''), COUNT(DISTINCT photo_id)
FROM photo_sources s WHERE chat_type <> 'upload' GROUP BY chat_jid, chat_type ORDER BY 4 DESC, 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatInfo
	for rows.Next() {
		var c ChatInfo
		if err := rows.Scan(&c.JID, &c.Type, &c.Name, &c.Photos); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SenderInfo is a sender with their photo count.
type SenderInfo struct {
	Key    string
	JID    string
	Name   string
	Photos int
}

// SendersSeen lists senders in the ticked groups (or, with onlyTicked false, anywhere),
// with distinct photo counts, most first.
func (s *Store) SendersSeen(ctx context.Context, onlyTicked bool) ([]SenderInfo, error) {
	q := `SELECT s.sender_key, MAX(s.sender_jid), COALESCE((SELECT sender_name FROM photo_sources x WHERE x.sender_key = s.sender_key AND x.sender_name <> '' ORDER BY x.created_at DESC, x.id DESC LIMIT 1), ''), COUNT(DISTINCT s.photo_id)
FROM photo_sources s`
	if onlyTicked {
		q += ` WHERE s.chat_jid IN (SELECT jid FROM watched_groups WHERE enabled = 1) AND`
	} else {
		q += ` WHERE`
	}
	q += ` s.chat_type <> 'upload' AND s.sender_key <> '' GROUP BY s.sender_key ORDER BY 4 DESC, 3`
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SenderInfo
	for rows.Next() {
		var x SenderInfo
		if err := rows.Scan(&x.Key, &x.JID, &x.Name, &x.Photos); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
