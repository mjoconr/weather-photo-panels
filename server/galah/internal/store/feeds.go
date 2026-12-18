package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Feed is one photo feed: its own bearer token and its own selection rule.
//
// A visible photo is on the feed when
//  1. there is no "never" override for (feed, photo), and
//  2. there is an "always" override, OR any one of the photo's sources matches the rule:
//     - an upload source, when IncludeUploads is on;
//     - a chat source whose chat is in Chats (or, with AllGroups, is any group), and, if
//     Senders is non-empty, whose sender is in Senders.
//
// The global Hide removes a photo from every feed.
type Feed struct {
	ID             string
	Name           string
	Token          string
	CreatedAt      time.Time
	AllGroups      bool     // every group galah ingests from, including ones ticked later
	IncludeUploads bool     // manual uploads
	Chats          []string // chat JIDs (groups today, direct chats later)
	Senders        []string // sender keys; empty = everyone
}

// Override modes.
const (
	OverrideAlways = "always"
	OverrideNever  = "never"
)

// ErrLastFeed is returned when deleting the only feed.
var ErrLastFeed = errors.New("cannot delete the last feed")

func newToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

const feedCols = `id, name, token, created_at, all_groups, include_uploads`

func scanFeed(sc interface{ Scan(...any) error }) (Feed, error) {
	var f Feed
	var created int64
	var all, up int
	err := sc.Scan(&f.ID, &f.Name, &f.Token, &created, &all, &up)
	f.CreatedAt, f.AllGroups, f.IncludeUploads = time.Unix(created, 0).UTC(), all != 0, up != 0
	return f, err
}

func (s *Store) loadRules(ctx context.Context, f *Feed) error {
	for _, q := range []struct {
		sql string
		dst *[]string
	}{
		{`SELECT chat_jid FROM feed_chats WHERE feed_id = ? ORDER BY chat_jid`, &f.Chats},
		{`SELECT sender_key FROM feed_senders WHERE feed_id = ? ORDER BY sender_key`, &f.Senders},
	} {
		rows, err := s.db.QueryContext(ctx, q.sql, f.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				rows.Close()
				return err
			}
			*q.dst = append(*q.dst, v)
		}
		rows.Close()
	}
	return nil
}

// Feeds lists every feed, the first (oldest, "original") one first.
func (s *Store) Feeds(ctx context.Context) ([]Feed, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+feedCols+` FROM feeds ORDER BY created_at, rowid`)
	if err != nil {
		return nil, err
	}
	var out []Feed
	for rows.Next() {
		f, err := scanFeed(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, f)
	}
	rows.Close()
	for i := range out {
		if err := s.loadRules(ctx, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Feed returns one feed by id.
func (s *Store) Feed(ctx context.Context, id string) (Feed, bool, error) {
	f, err := scanFeed(s.db.QueryRowContext(ctx, `SELECT `+feedCols+` FROM feeds WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return f, false, nil
	}
	if err != nil {
		return f, false, err
	}
	return f, true, s.loadRules(ctx, &f)
}

// FeedByToken maps a bearer token to its feed. Every feed's token is compared in
// constant time (hashing first, so lengths never leak).
func (s *Store) FeedByToken(ctx context.Context, token string) (Feed, bool) {
	if token == "" {
		return Feed{}, false
	}
	feeds, err := s.Feeds(ctx)
	if err != nil {
		return Feed{}, false
	}
	hg := sha256.Sum256([]byte(token))
	var found Feed
	ok := false
	for _, f := range feeds {
		hw := sha256.Sum256([]byte(f.Token))
		if subtle.ConstantTimeCompare(hg[:], hw[:]) == 1 {
			found, ok = f, true
		}
	}
	return found, ok
}

// FirstFeed is the original feed (the one the pre-feeds device token became).
func (s *Store) FirstFeed(ctx context.Context) (Feed, bool) {
	feeds, err := s.Feeds(ctx)
	if err != nil || len(feeds) == 0 {
		return Feed{}, false
	}
	return feeds[0], true
}

// CreateFeed adds a feed with a fresh token. It shows nothing until rules are set.
func (s *Store) CreateFeed(ctx context.Context, name string) (Feed, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "New feed"
	}
	f := Feed{ID: NewID(), Name: name, Token: newToken(), CreatedAt: time.Now()}
	_, err := s.db.ExecContext(ctx, `INSERT INTO feeds (id, name, token, created_at, all_groups, include_uploads) VALUES (?,?,?,?,0,0)`,
		f.ID, f.Name, f.Token, f.CreatedAt.Unix())
	return f, err
}

// RenameFeed changes a feed's display name.
func (s *Store) RenameFeed(ctx context.Context, id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("a feed needs a name")
	}
	return s.mustAffect(s.db.ExecContext(ctx, `UPDATE feeds SET name = ? WHERE id = ?`, name, id))
}

func (s *Store) mustAffect(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetFeedRules replaces a feed's selection rule.
func (s *Store) SetFeedRules(ctx context.Context, id string, allGroups, includeUploads bool, chats, senders []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.mustAffect(tx.ExecContext(ctx, `UPDATE feeds SET all_groups = ?, include_uploads = ? WHERE id = ?`, b2i(allGroups), b2i(includeUploads), id)); err != nil {
		return err
	}
	for _, t := range []string{"feed_chats", "feed_senders"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+t+` WHERE feed_id = ?`, id); err != nil {
			return err
		}
	}
	for _, c := range chats {
		if c = strings.TrimSpace(c); c != "" {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO feed_chats (feed_id, chat_jid) VALUES (?,?)`, id, c); err != nil {
				return err
			}
		}
	}
	for _, k := range senders {
		if k = strings.TrimSpace(k); k != "" {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO feed_senders (feed_id, sender_key) VALUES (?,?)`, id, k); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// RegenerateFeedToken gives the feed a new token (the old one stops working at once).
// The first feed's token is mirrored into settings.device_token so an older galah binary
// pointed at the same database keeps working.
func (s *Store) RegenerateFeedToken(ctx context.Context, id string) (string, error) {
	tok := newToken()
	if err := s.mustAffect(s.db.ExecContext(ctx, `UPDATE feeds SET token = ? WHERE id = ?`, tok, id)); err != nil {
		return "", err
	}
	if first, ok := s.FirstFeed(ctx); ok && first.ID == id {
		if err := s.SetSetting(ctx, SettingDeviceToken, tok); err != nil {
			return "", err
		}
	}
	return tok, nil
}

// DeleteFeed removes a feed, its rules and overrides. The last feed cannot be deleted.
func (s *Store) DeleteFeed(ctx context.Context, id string) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM feeds`).Scan(&n); err != nil {
		return err
	}
	if n <= 1 {
		return ErrLastFeed
	}
	first, hadFirst := s.FirstFeed(ctx)
	if err := s.mustAffect(s.db.ExecContext(ctx, `DELETE FROM feeds WHERE id = ?`, id)); err != nil {
		return err
	}
	if hadFirst && first.ID == id { // the next feed is now "the" device token
		if nf, ok := s.FirstFeed(ctx); ok {
			return s.SetSetting(ctx, SettingDeviceToken, nf.Token)
		}
	}
	return nil
}

// ---- overrides ----

// SetOverride sets "always"/"never" for a (feed, photo); mode "" removes the override.
func (s *Store) SetOverride(ctx context.Context, feedID, photoID, mode string) error {
	switch mode {
	case "":
		_, err := s.db.ExecContext(ctx, `DELETE FROM feed_overrides WHERE feed_id = ? AND photo_id = ?`, feedID, photoID)
		return err
	case OverrideAlways, OverrideNever:
		_, err := s.db.ExecContext(ctx, `INSERT INTO feed_overrides (feed_id, photo_id, mode) VALUES (?,?,?)
ON CONFLICT(feed_id, photo_id) DO UPDATE SET mode = excluded.mode`, feedID, photoID, mode)
		return err
	}
	return fmt.Errorf("bad override mode %q", mode)
}

// Overrides returns a photo's per-feed overrides keyed by feed id.
func (s *Store) Overrides(ctx context.Context, photoID string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT feed_id, mode FROM feed_overrides WHERE photo_id = ?`, photoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var f, m string
		if err := rows.Scan(&f, &m); err != nil {
			return nil, err
		}
		out[f] = m
	}
	return out, rows.Err()
}

// ---- selection ----

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

func strArgs(ss []string) []any {
	out := make([]any, len(ss))
	for i, v := range ss {
		out[i] = v
	}
	return out
}

// ruleClause is the rule part of the selection (any source matches), as SQL over photos p.
func ruleClause(f Feed) (string, []any) {
	var ors []string
	var args []any
	if f.IncludeUploads {
		ors = append(ors, `s.chat_type = 'upload'`)
	}
	chat := ""
	switch {
	case f.AllGroups && len(f.Chats) > 0:
		chat = `(s.chat_type = 'group' OR s.chat_jid IN (` + placeholders(len(f.Chats)) + `))`
		args = append(args, strArgs(f.Chats)...)
	case f.AllGroups:
		chat = `s.chat_type = 'group'`
	case len(f.Chats) > 0:
		chat = `s.chat_jid IN (` + placeholders(len(f.Chats)) + `)`
		args = append(args, strArgs(f.Chats)...)
	}
	if chat != "" {
		if len(f.Senders) > 0 {
			chat = `(` + chat + ` AND s.sender_key IN (` + placeholders(len(f.Senders)) + `))`
			args = append(args, strArgs(f.Senders)...)
		}
		ors = append(ors, chat)
	}
	if len(ors) == 0 {
		return `0`, nil
	}
	return `EXISTS (SELECT 1 FROM photo_sources s WHERE s.photo_id = p.id AND (` + strings.Join(ors, ` OR `) + `))`, args
}

// selectClause is the full feed membership test over photos p (hidden is separate).
func selectClause(f Feed) (string, []any) {
	rule, ruleArgs := ruleClause(f)
	clause := `(NOT EXISTS (SELECT 1 FROM feed_overrides o WHERE o.feed_id = ? AND o.photo_id = p.id AND o.mode = 'never')
AND (EXISTS (SELECT 1 FROM feed_overrides o WHERE o.feed_id = ? AND o.photo_id = p.id AND o.mode = 'always') OR ` + rule + `))`
	args := append([]any{f.ID, f.ID}, ruleArgs...)
	return clause, args
}

// ListFeedPhotos returns the feed's visible photos, newest first (the feed API).
func (s *Store) ListFeedPhotos(ctx context.Context, f Feed, limit int) ([]Photo, error) {
	clause, args := selectClause(f)
	q := `SELECT ` + photoCols + ` FROM photos p WHERE p.hidden = 0 AND ` + clause + ` ORDER BY taken_at DESC, created_at DESC, id DESC`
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

// PhotoInFeed reports whether a visible photo is on the feed.
func (s *Store) PhotoInFeed(ctx context.Context, f Feed, photoID string) bool {
	clause, args := selectClause(f)
	var n int
	args = append(args, photoID)
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM photos p WHERE p.hidden = 0 AND `+clause+` AND p.id = ?`, args...).Scan(&n)
	return err == nil && n > 0
}

// CountFeedPhotos counts the feed's visible photos.
func (s *Store) CountFeedPhotos(ctx context.Context, f Feed) int {
	clause, args := selectClause(f)
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM photos p WHERE p.hidden = 0 AND `+clause, args...).Scan(&n); err != nil {
		return 0
	}
	return n
}

// FeedState is one feed's relationship to a photo.
type FeedState struct {
	Feed      Feed
	RuleMatch bool   // the rule alone selects it (ignoring overrides and Hide)
	Override  string // "", always or never
	Shown     bool   // effective: rule + override (Hide is global and separate)
}

// FeedStates evaluates every feed for one photo.
func (s *Store) FeedStates(ctx context.Context, photoID string) ([]FeedState, error) {
	feeds, err := s.Feeds(ctx)
	if err != nil {
		return nil, err
	}
	ov, err := s.Overrides(ctx, photoID)
	if err != nil {
		return nil, err
	}
	out := make([]FeedState, 0, len(feeds))
	for _, f := range feeds {
		rule, args := ruleClause(f)
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM photos p WHERE p.id = ? AND `+rule, append([]any{photoID}, args...)...).Scan(&n); err != nil {
			return nil, err
		}
		st := FeedState{Feed: f, RuleMatch: n > 0, Override: ov[f.ID]}
		st.Shown = st.RuleMatch
		switch st.Override {
		case OverrideAlways:
			st.Shown = true
		case OverrideNever:
			st.Shown = false
		}
		out = append(out, st)
	}
	return out, nil
}

// SetFeedShown makes a photo shown / not shown on a feed by adding the smallest
// override: none when the rule already gives that answer.
func (s *Store) SetFeedShown(ctx context.Context, feedID, photoID string, shown bool) error {
	states, err := s.FeedStates(ctx, photoID)
	if err != nil {
		return err
	}
	for _, st := range states {
		if st.Feed.ID != feedID {
			continue
		}
		mode := ""
		if shown != st.RuleMatch {
			mode = OverrideNever
			if shown {
				mode = OverrideAlways
			}
		}
		return s.SetOverride(ctx, feedID, photoID, mode)
	}
	return ErrNotFound
}
