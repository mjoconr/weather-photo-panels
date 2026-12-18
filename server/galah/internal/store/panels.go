package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// Per-panel tokens and phone-scan pairing.
//
// A panel asks galah for a pairing request (POST /api/v1/pair/request) and shows the
// returned user code as a QR code. Scanning it opens /admin/pair?code=... (admin, LAN or
// VPN only), where the admin picks a feed and approves. The panel polls with its secret
// and, once approved, receives its own token exactly once. The token is minted at that
// moment and only its SHA-256 is stored, so no plaintext token is ever kept.
//
// Panel tokens are revocable one by one. Feeds' shared tokens keep working alongside
// them while panels are moved over.
const schemaPanels = `
CREATE TABLE IF NOT EXISTS panel_tokens (
	id           TEXT PRIMARY KEY,
	feed_id     TEXT NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
	device_id    TEXT NOT NULL DEFAULT '',
	board        TEXT NOT NULL DEFAULT '',
	label        TEXT NOT NULL DEFAULT '',
	token_hash   TEXT NOT NULL UNIQUE,
	created_at   INTEGER NOT NULL,
	last_seen_at INTEGER NOT NULL DEFAULT 0,
	revoked_at   INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS panel_tokens_feed_idx ON panel_tokens (feed_id);
CREATE TABLE IF NOT EXISTS pairing_requests (
	id          TEXT PRIMARY KEY,
	poll_hash   TEXT NOT NULL,
	user_code   TEXT NOT NULL UNIQUE,
	device_id   TEXT NOT NULL DEFAULT '',
	board       TEXT NOT NULL DEFAULT '',
	status      TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected')),
	feed_id    TEXT NOT NULL DEFAULT '',
	label       TEXT NOT NULL DEFAULT '',
	created_at  INTEGER NOT NULL,
	expires_at  INTEGER NOT NULL
);
`

// Pairing request states as the panel sees them.
const (
	PairPending  = "pending"
	PairApproved = "approved"
	PairRejected = "rejected"
	PairExpired  = "expired"
)

// PairTTL is how long a pairing request (and an approval waiting for pickup) lives.
const PairTTL = 10 * time.Minute

// MaxPendingPairs caps open requests, so the public request endpoint cannot fill the table.
const MaxPendingPairs = 20

// ErrTooManyPairs is returned when MaxPendingPairs requests are already open.
var ErrTooManyPairs = errors.New("too many pairing requests are waiting; try again later")

// ErrPairNotPending is returned when approving or rejecting a request that is no longer pending.
var ErrPairNotPending = errors.New("that pairing request is no longer waiting (expired or already handled)")

// PanelToken is one paired panel's token (only its hash is kept).
type PanelToken struct {
	ID         string
	FeedID     string
	DeviceID   string
	Board      string
	Label      string
	CreatedAt  time.Time
	LastSeenAt time.Time // zero = never used
	RevokedAt  time.Time // zero = active
}

// Active reports whether the token still works.
func (t PanelToken) Active() bool { return t.RevokedAt.IsZero() }

// PairRequest is a panel waiting to be paired.
type PairRequest struct {
	ID        string
	UserCode  string
	DeviceID  string
	Board     string
	Status    string
	FeedID    string
	Label     string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// PairStart is what a panel gets back when it asks to pair. PollSecret is returned once
// and only its hash is kept.
type PairStart struct {
	PairRequest
	PollSecret string
}

// PairPoll is the answer to a panel's poll. Token is set once, on the approved poll.
type PairPoll struct {
	Status   string
	Token    string
	FeedID   string
	FeedName string
}

// SetClock replaces the store's clock (tests).
func (s *Store) SetClock(now func() time.Time) { s.now = now }

func (s *Store) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Store) migratePanels(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, schemaPanels)
	return err
}

func hashSecret(v string) string {
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:])
}

// userCodeAlphabet avoids look-alike characters (0/O, 1/I/L).
const userCodeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

func newUserCode() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	out := make([]byte, 0, 9)
	for i, c := range b {
		if i == 4 {
			out = append(out, '-')
		}
		out = append(out, userCodeAlphabet[int(c)%len(userCodeAlphabet)])
	}
	return string(out)
}

// NormalizeUserCode upper-cases a typed or scanned code and restores its dash.
func NormalizeUserCode(c string) string {
	c = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(c)))
	if len(c) != 8 {
		return c
	}
	return c[:4] + "-" + c[4:]
}

// prunePairs drops requests that expired more than a day ago.
func (s *Store) prunePairs(ctx context.Context) {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM pairing_requests WHERE expires_at < ?`, s.clock().Add(-24*time.Hour).Unix())
}

// StartPairing opens a pairing request for a panel.
func (s *Store) StartPairing(ctx context.Context, device, board string) (PairStart, error) {
	device = strings.ToLower(strings.TrimSpace(device))
	if device == "" || board == "" {
		return PairStart{}, errors.New("device and board are required")
	}
	s.prunePairs(ctx)
	now := s.clock()
	var open int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pairing_requests WHERE status = 'pending' AND expires_at > ?`, now.Unix()).Scan(&open); err != nil {
		return PairStart{}, err
	}
	if open >= MaxPendingPairs {
		return PairStart{}, ErrTooManyPairs
	}
	p := PairStart{PairRequest: PairRequest{ID: NewID(), DeviceID: device, Board: board, Status: PairPending,
		CreatedAt: now, ExpiresAt: now.Add(PairTTL)}, PollSecret: newToken()}
	for try := 0; ; try++ {
		p.UserCode = newUserCode()
		_, err := s.db.ExecContext(ctx, `INSERT INTO pairing_requests (id, poll_hash, user_code, device_id, board, status, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, 'pending', ?, ?)`, p.ID, hashSecret(p.PollSecret), p.UserCode, device, board, now.Unix(), p.ExpiresAt.Unix())
		if err == nil {
			return p, nil
		}
		if !strings.Contains(err.Error(), "UNIQUE") || try > 5 {
			return PairStart{}, err
		}
	}
}

const pairCols = `id, user_code, device_id, board, status, feed_id, label, created_at, expires_at`

func scanPair(sc interface{ Scan(...any) error }) (PairRequest, error) {
	var p PairRequest
	var c, e int64
	err := sc.Scan(&p.ID, &p.UserCode, &p.DeviceID, &p.Board, &p.Status, &p.FeedID, &p.Label, &c, &e)
	p.CreatedAt, p.ExpiresAt = time.Unix(c, 0).UTC(), time.Unix(e, 0).UTC()
	return p, err
}

// PendingPairs lists requests still waiting for the admin, newest first.
func (s *Store) PendingPairs(ctx context.Context) ([]PairRequest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pairCols+` FROM pairing_requests
		WHERE status = 'pending' AND expires_at > ? ORDER BY created_at DESC`, s.clock().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PairRequest
	for rows.Next() {
		p, err := scanPair(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// decidePair approves (feedID set) or rejects a pending, unexpired request by id.
func (s *Store) decidePair(ctx context.Context, id, status, feedID, label string) error {
	now := s.clock()
	exp := now.Add(PairTTL) // an approval waits PairTTL for the panel to pick it up
	res, err := s.db.ExecContext(ctx, `UPDATE pairing_requests SET status = ?, feed_id = ?, label = ?, expires_at = ?
		WHERE id = ? AND status = 'pending' AND expires_at > ?`, status, feedID, label, exp.Unix(), id, now.Unix())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrPairNotPending
	}
	return nil
}

// ApprovePairing approves a waiting panel for a feed. Its token is minted when the panel
// next polls.
func (s *Store) ApprovePairing(ctx context.Context, id, feedID, label string) error {
	if _, ok, err := s.Feed(ctx, feedID); err != nil {
		return err
	} else if !ok {
		return errors.New("choose a feed")
	}
	label = strings.TrimSpace(label)
	if len(label) > 60 {
		label = label[:60]
	}
	return s.decidePair(ctx, id, PairApproved, feedID, label)
}

// RejectPairing refuses a waiting panel.
func (s *Store) RejectPairing(ctx context.Context, id string) error {
	return s.decidePair(ctx, id, PairRejected, "", "")
}

// PollPairing answers a panel's poll. A wrong id or secret is ErrNotFound. Approved,
// rejected and expired answers are given once; the request is then gone. The approved
// answer carries the new token, minted here, of which only the hash is stored.
func (s *Store) PollPairing(ctx context.Context, id, secret string) (PairPoll, error) {
	if id == "" || secret == "" {
		return PairPoll{}, ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PairPoll{}, err
	}
	defer tx.Rollback()
	var hash string
	p, err := scanPairWithHash(tx.QueryRowContext(ctx, `SELECT `+pairCols+`, poll_hash FROM pairing_requests WHERE id = ?`, id), &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return PairPoll{}, ErrNotFound
	}
	if err != nil {
		return PairPoll{}, err
	}
	if !equalHex(hash, hashSecret(secret)) {
		return PairPoll{}, ErrNotFound
	}
	now := s.clock()
	finish := func(out PairPoll) (PairPoll, error) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM pairing_requests WHERE id = ?`, id); err != nil {
			return PairPoll{}, err
		}
		return out, tx.Commit()
	}
	switch {
	case p.Status == PairRejected:
		return finish(PairPoll{Status: PairRejected})
	case !p.ExpiresAt.After(now):
		return finish(PairPoll{Status: PairExpired})
	case p.Status == PairPending:
		return PairPoll{Status: PairPending}, nil
	}
	// approved: mint the panel's token
	var feedName string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM feeds WHERE id = ?`, p.FeedID).Scan(&feedName); err != nil {
		if errors.Is(err, sql.ErrNoRows) { // feed deleted meanwhile
			return finish(PairPoll{Status: PairRejected})
		}
		return PairPoll{}, err
	}
	tok := newToken()
	if _, err := tx.ExecContext(ctx, `INSERT INTO panel_tokens (id, feed_id, device_id, board, label, token_hash, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, NewID(), p.FeedID, p.DeviceID, p.Board, p.Label, hashSecret(tok), now.Unix()); err != nil {
		return PairPoll{}, err
	}
	return finish(PairPoll{Status: PairApproved, Token: tok, FeedID: p.FeedID, FeedName: feedName})
}

func scanPairWithHash(row *sql.Row, hash *string) (PairRequest, error) {
	var p PairRequest
	var c, e int64
	err := row.Scan(&p.ID, &p.UserCode, &p.DeviceID, &p.Board, &p.Status, &p.FeedID, &p.Label, &c, &e, hash)
	p.CreatedAt, p.ExpiresAt = time.Unix(c, 0).UTC(), time.Unix(e, 0).UTC()
	return p, err
}

func equalHex(a, b string) bool {
	ha, hb := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return ha == hb
}

// FeedByPanelToken maps an active panel token to its feed and notes when it was used
// (at most once a minute, to spare the database).
func (s *Store) FeedByPanelToken(ctx context.Context, token string) (Feed, bool) {
	if token == "" {
		return Feed{}, false
	}
	var id, feedID string
	var seen int64
	err := s.db.QueryRowContext(ctx, `SELECT id, feed_id, last_seen_at FROM panel_tokens WHERE token_hash = ? AND revoked_at = 0`,
		hashSecret(token)).Scan(&id, &feedID, &seen)
	if err != nil {
		return Feed{}, false
	}
	f, ok, err := s.Feed(ctx, feedID)
	if err != nil || !ok {
		return Feed{}, false
	}
	if now := s.clock().Unix(); now-seen >= 60 {
		_, _ = s.db.ExecContext(ctx, `UPDATE panel_tokens SET last_seen_at = ? WHERE id = ?`, now, id)
	}
	return f, true
}

// FeedForToken resolves a bearer token: a paired panel's own token first, then (during
// the changeover) a feed's shared token.
func (s *Store) FeedForToken(ctx context.Context, token string) (Feed, bool) {
	if f, ok := s.FeedByPanelToken(ctx, token); ok {
		return f, true
	}
	return s.FeedByToken(ctx, token)
}

// PanelTokens lists paired panels, active first, newest first.
func (s *Store) PanelTokens(ctx context.Context) ([]PanelToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, feed_id, device_id, board, label, created_at, last_seen_at, revoked_at
		FROM panel_tokens ORDER BY revoked_at <> 0, created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PanelToken
	unix := func(v int64) time.Time {
		if v == 0 {
			return time.Time{}
		}
		return time.Unix(v, 0).UTC()
	}
	for rows.Next() {
		var t PanelToken
		var c, seen, rev int64
		if err := rows.Scan(&t.ID, &t.FeedID, &t.DeviceID, &t.Board, &t.Label, &c, &seen, &rev); err != nil {
			return nil, err
		}
		t.CreatedAt, t.LastSeenAt, t.RevokedAt = unix(c), unix(seen), unix(rev)
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokePanelToken stops one panel's token at once.
func (s *Store) RevokePanelToken(ctx context.Context, id string) error {
	return s.mustAffect(s.db.ExecContext(ctx, `UPDATE panel_tokens SET revoked_at = ? WHERE id = ? AND revoked_at = 0`, s.clock().Unix(), id))
}

// MovePanelToken switches an active paired panel to another feed. Its token keeps
// working and serves the new feed's photos from then on.
func (s *Store) MovePanelToken(ctx context.Context, id, feedID string) (PanelToken, error) {
	if _, ok, err := s.Feed(ctx, feedID); err != nil {
		return PanelToken{}, err
	} else if !ok {
		return PanelToken{}, errors.New("choose a feed")
	}
	var t PanelToken
	err := s.db.QueryRowContext(ctx, `SELECT id, device_id, board, label FROM panel_tokens WHERE id = ? AND revoked_at = 0`, id).
		Scan(&t.ID, &t.DeviceID, &t.Board, &t.Label)
	if errors.Is(err, sql.ErrNoRows) {
		return PanelToken{}, ErrNotFound
	}
	if err != nil {
		return PanelToken{}, err
	}
	if err := s.mustAffect(s.db.ExecContext(ctx, `UPDATE panel_tokens SET feed_id = ? WHERE id = ? AND revoked_at = 0`, feedID, id)); err != nil {
		return PanelToken{}, err
	}
	t.FeedID = feedID
	if t.DeviceID != "" {
		if err := s.MoveDeviceFeed(ctx, t.Board, t.DeviceID, feedID); err != nil {
			return t, err
		}
	}
	return t, nil
}

// DeletePanelToken removes a revoked token's row.
func (s *Store) DeletePanelToken(ctx context.Context, id string) error {
	return s.mustAffect(s.db.ExecContext(ctx, `DELETE FROM panel_tokens WHERE id = ? AND revoked_at <> 0`, id))
}

// ErrEmptyPanelLabel is returned when renaming a panel to a blank label.
var ErrEmptyPanelLabel = errors.New("a panel needs a name")

// MaxPanelLabel is the longest panel label kept, in characters.
const MaxPanelLabel = 60

// RenamePanel changes a paired panel's label (trimmed, at most MaxPanelLabel characters).
// A blank label is refused; an unknown panel id returns ErrNotFound. The panel's token
// and feed are not touched.
func (s *Store) RenamePanel(ctx context.Context, id, label string) error {
	label = strings.TrimSpace(label)
	if label == "" {
		return ErrEmptyPanelLabel
	}
	if r := []rune(label); len(r) > MaxPanelLabel {
		label = string(r[:MaxPanelLabel])
	}
	return s.mustAffect(s.db.ExecContext(ctx, `UPDATE panel_tokens SET label = ? WHERE id = ?`, label, id))
}
