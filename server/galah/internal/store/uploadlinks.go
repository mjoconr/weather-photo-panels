package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"strings"
	"time"
)

// Phone upload links: a secret URL (/u/<token>) that lets someone add photos to exactly
// one feed from a phone, without reaching /admin.
//
// The token is stored as it is, like a feed's token (feeds.token), because the admin page
// has to show the link again for its Copy button and the shortcut instructions. Panel
// tokens are handed out once and so keep only a hash; an upload link cannot work that way
// unless the link is shown only at creation.
const schemaUploadLinks = `
CREATE TABLE IF NOT EXISTS upload_links (
	id             TEXT PRIMARY KEY,
	feed_id        TEXT NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
	token          TEXT NOT NULL UNIQUE,
	label          TEXT NOT NULL DEFAULT '',
	default_sender TEXT NOT NULL DEFAULT '',
	created_at     INTEGER NOT NULL,
	last_used_at   INTEGER NOT NULL DEFAULT 0,
	revoked_at     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS upload_links_feed_idx ON upload_links (feed_id);
`

// UploadLink is one phone upload link for one feed.
type UploadLink struct {
	ID            string
	FeedID        string
	Token         string
	Label         string
	DefaultSender string
	CreatedAt     time.Time
	LastUsedAt    time.Time // zero when never used
	RevokedAt     time.Time // zero while active
}

// Revoked reports whether the link has been revoked (or rotated away).
func (l UploadLink) Revoked() bool { return !l.RevokedAt.IsZero() }

func (s *Store) migrateUploadLinks(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, schemaUploadLinks)
	return err
}

// newLinkToken returns a URL-safe random token (192 bits, 32 characters).
func newLinkToken() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

const uploadLinkCols = `id, feed_id, token, label, default_sender, created_at, last_used_at, revoked_at`

func scanUploadLink(sc interface{ Scan(...any) error }) (UploadLink, error) {
	var l UploadLink
	var created, used, revoked int64
	err := sc.Scan(&l.ID, &l.FeedID, &l.Token, &l.Label, &l.DefaultSender, &created, &used, &revoked)
	l.CreatedAt = time.Unix(created, 0).UTC()
	if used > 0 {
		l.LastUsedAt = time.Unix(used, 0).UTC()
	}
	if revoked > 0 {
		l.RevokedAt = time.Unix(revoked, 0).UTC()
	}
	return l, err
}

func cleanLinkText(v string, max int) string {
	v = strings.Join(strings.Fields(v), " ")
	if r := []rune(v); len(r) > max {
		v = string(r[:max])
	}
	return v
}

// CreateUploadLink makes a new link for one feed.
func (s *Store) CreateUploadLink(ctx context.Context, feedID, label, defaultSender string) (UploadLink, error) {
	if _, ok, err := s.Feed(ctx, feedID); err != nil {
		return UploadLink{}, err
	} else if !ok {
		return UploadLink{}, ErrNotFound
	}
	l := UploadLink{ID: NewID(), FeedID: feedID, Token: newLinkToken(), Label: cleanLinkText(label, 60),
		DefaultSender: cleanLinkText(defaultSender, 80), CreatedAt: time.Now()}
	_, err := s.db.ExecContext(ctx, `INSERT INTO upload_links (id, feed_id, token, label, default_sender, created_at) VALUES (?,?,?,?,?,?)`,
		l.ID, l.FeedID, l.Token, l.Label, l.DefaultSender, l.CreatedAt.Unix())
	return l, err
}

// UploadLinks lists a feed's links, active ones first, newest first.
func (s *Store) UploadLinks(ctx context.Context, feedID string) ([]UploadLink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+uploadLinkCols+` FROM upload_links WHERE feed_id = ? ORDER BY (revoked_at <> 0), created_at DESC, rowid DESC`, feedID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UploadLink
	for rows.Next() {
		l, err := scanUploadLink(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// UploadLinkByToken finds the active link with this token. Revoked and unknown tokens
// both report false, so callers cannot tell them apart.
func (s *Store) UploadLinkByToken(ctx context.Context, token string) (UploadLink, bool) {
	if token == "" || len(token) > 128 {
		return UploadLink{}, false
	}
	links, err := s.db.QueryContext(ctx, `SELECT `+uploadLinkCols+` FROM upload_links WHERE revoked_at = 0`)
	if err != nil {
		return UploadLink{}, false
	}
	defer links.Close()
	var found UploadLink
	ok := false
	for links.Next() {
		l, err := scanUploadLink(links)
		if err != nil {
			return UploadLink{}, false
		}
		if constantEqual(l.Token, token) {
			found, ok = l, true
		}
	}
	return found, ok && links.Err() == nil
}

// RevokeUploadLink stops a link working. Revoking twice is harmless.
func (s *Store) RevokeUploadLink(ctx context.Context, feedID, id string) error {
	return s.mustAffect(s.db.ExecContext(ctx, `UPDATE upload_links SET revoked_at = ? WHERE id = ? AND feed_id = ? AND revoked_at = 0`, time.Now().Unix(), id, feedID))
}

// RotateUploadLink replaces a link's token: the old URL stops working at once and the
// new one keeps the same label and default sender. A revoked link is not rotated.
func (s *Store) RotateUploadLink(ctx context.Context, feedID, id string) (string, error) {
	tok := newLinkToken()
	err := s.mustAffect(s.db.ExecContext(ctx, `UPDATE upload_links SET token = ?, last_used_at = 0 WHERE id = ? AND feed_id = ? AND revoked_at = 0`, tok, id, feedID))
	return tok, err
}

// DeleteUploadLink removes a revoked link. An active link must be revoked first.
func (s *Store) DeleteUploadLink(ctx context.Context, feedID, id string) error {
	return s.mustAffect(s.db.ExecContext(ctx, `DELETE FROM upload_links WHERE id = ? AND feed_id = ? AND revoked_at <> 0`, id, feedID))
}

// TouchUploadLink records that the link was used to add photos.
func (s *Store) TouchUploadLink(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE upload_links SET last_used_at = ? WHERE id = ?`, time.Now().Unix(), id)
	return err
}

// constantEqual compares in constant time (hashing first so lengths never leak).
func constantEqual(a, b string) bool {
	ha, hb := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}
