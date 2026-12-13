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

// Frame is one photo frame: its own bearer token and its own selection rule.
//
// A visible photo is on the frame when
//  1. there is no "never" override for (frame, photo), and
//  2. there is an "always" override, OR any one of the photo's sources matches the rule:
//     - an upload source, when IncludeUploads is on;
//     - a chat source whose chat is in Chats (or, with AllGroups, is any group), and, if
//     Senders is non-empty, whose sender is in Senders.
//
// The global Hide removes a photo from every frame.
type Frame struct {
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

// ErrLastFrame is returned when deleting the only frame.
var ErrLastFrame = errors.New("cannot delete the last frame")

func newToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

const frameCols = `id, name, token, created_at, all_groups, include_uploads`

func scanFrame(sc interface{ Scan(...any) error }) (Frame, error) {
	var f Frame
	var created int64
	var all, up int
	err := sc.Scan(&f.ID, &f.Name, &f.Token, &created, &all, &up)
	f.CreatedAt, f.AllGroups, f.IncludeUploads = time.Unix(created, 0).UTC(), all != 0, up != 0
	return f, err
}

func (s *Store) loadRules(ctx context.Context, f *Frame) error {
	for _, q := range []struct {
		sql string
		dst *[]string
	}{
		{`SELECT chat_jid FROM frame_chats WHERE frame_id = ? ORDER BY chat_jid`, &f.Chats},
		{`SELECT sender_key FROM frame_senders WHERE frame_id = ? ORDER BY sender_key`, &f.Senders},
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

// Frames lists every frame, the first (oldest, "original") one first.
func (s *Store) Frames(ctx context.Context) ([]Frame, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+frameCols+` FROM frames ORDER BY created_at, rowid`)
	if err != nil {
		return nil, err
	}
	var out []Frame
	for rows.Next() {
		f, err := scanFrame(rows)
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

// Frame returns one frame by id.
func (s *Store) Frame(ctx context.Context, id string) (Frame, bool, error) {
	f, err := scanFrame(s.db.QueryRowContext(ctx, `SELECT `+frameCols+` FROM frames WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return f, false, nil
	}
	if err != nil {
		return f, false, err
	}
	return f, true, s.loadRules(ctx, &f)
}

// FrameByToken maps a bearer token to its frame. Every frame's token is compared in
// constant time (hashing first, so lengths never leak).
func (s *Store) FrameByToken(ctx context.Context, token string) (Frame, bool) {
	if token == "" {
		return Frame{}, false
	}
	frames, err := s.Frames(ctx)
	if err != nil {
		return Frame{}, false
	}
	hg := sha256.Sum256([]byte(token))
	var found Frame
	ok := false
	for _, f := range frames {
		hw := sha256.Sum256([]byte(f.Token))
		if subtle.ConstantTimeCompare(hg[:], hw[:]) == 1 {
			found, ok = f, true
		}
	}
	return found, ok
}

// FirstFrame is the original frame (the one the pre-frames device token became).
func (s *Store) FirstFrame(ctx context.Context) (Frame, bool) {
	frames, err := s.Frames(ctx)
	if err != nil || len(frames) == 0 {
		return Frame{}, false
	}
	return frames[0], true
}

// CreateFrame adds a frame with a fresh token. It shows nothing until rules are set.
func (s *Store) CreateFrame(ctx context.Context, name string) (Frame, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "New frame"
	}
	f := Frame{ID: NewID(), Name: name, Token: newToken(), CreatedAt: time.Now()}
	_, err := s.db.ExecContext(ctx, `INSERT INTO frames (id, name, token, created_at, all_groups, include_uploads) VALUES (?,?,?,?,0,0)`,
		f.ID, f.Name, f.Token, f.CreatedAt.Unix())
	return f, err
}

// RenameFrame changes a frame's display name.
func (s *Store) RenameFrame(ctx context.Context, id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("a frame needs a name")
	}
	return s.mustAffect(s.db.ExecContext(ctx, `UPDATE frames SET name = ? WHERE id = ?`, name, id))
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

// SetFrameRules replaces a frame's selection rule.
func (s *Store) SetFrameRules(ctx context.Context, id string, allGroups, includeUploads bool, chats, senders []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.mustAffect(tx.ExecContext(ctx, `UPDATE frames SET all_groups = ?, include_uploads = ? WHERE id = ?`, b2i(allGroups), b2i(includeUploads), id)); err != nil {
		return err
	}
	for _, t := range []string{"frame_chats", "frame_senders"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+t+` WHERE frame_id = ?`, id); err != nil {
			return err
		}
	}
	for _, c := range chats {
		if c = strings.TrimSpace(c); c != "" {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO frame_chats (frame_id, chat_jid) VALUES (?,?)`, id, c); err != nil {
				return err
			}
		}
	}
	for _, k := range senders {
		if k = strings.TrimSpace(k); k != "" {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO frame_senders (frame_id, sender_key) VALUES (?,?)`, id, k); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// RegenerateFrameToken gives the frame a new token (the old one stops working at once).
// The first frame's token is mirrored into settings.device_token so an older galah binary
// pointed at the same database keeps working.
func (s *Store) RegenerateFrameToken(ctx context.Context, id string) (string, error) {
	tok := newToken()
	if err := s.mustAffect(s.db.ExecContext(ctx, `UPDATE frames SET token = ? WHERE id = ?`, tok, id)); err != nil {
		return "", err
	}
	if first, ok := s.FirstFrame(ctx); ok && first.ID == id {
		if err := s.SetSetting(ctx, SettingDeviceToken, tok); err != nil {
			return "", err
		}
	}
	return tok, nil
}

// DeleteFrame removes a frame, its rules and overrides. The last frame cannot be deleted.
func (s *Store) DeleteFrame(ctx context.Context, id string) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM frames`).Scan(&n); err != nil {
		return err
	}
	if n <= 1 {
		return ErrLastFrame
	}
	first, hadFirst := s.FirstFrame(ctx)
	if err := s.mustAffect(s.db.ExecContext(ctx, `DELETE FROM frames WHERE id = ?`, id)); err != nil {
		return err
	}
	if hadFirst && first.ID == id { // the next frame is now "the" device token
		if nf, ok := s.FirstFrame(ctx); ok {
			return s.SetSetting(ctx, SettingDeviceToken, nf.Token)
		}
	}
	return nil
}

// ---- overrides ----

// SetOverride sets "always"/"never" for a (frame, photo); mode "" removes the override.
func (s *Store) SetOverride(ctx context.Context, frameID, photoID, mode string) error {
	switch mode {
	case "":
		_, err := s.db.ExecContext(ctx, `DELETE FROM frame_overrides WHERE frame_id = ? AND photo_id = ?`, frameID, photoID)
		return err
	case OverrideAlways, OverrideNever:
		_, err := s.db.ExecContext(ctx, `INSERT INTO frame_overrides (frame_id, photo_id, mode) VALUES (?,?,?)
ON CONFLICT(frame_id, photo_id) DO UPDATE SET mode = excluded.mode`, frameID, photoID, mode)
		return err
	}
	return fmt.Errorf("bad override mode %q", mode)
}

// Overrides returns a photo's per-frame overrides keyed by frame id.
func (s *Store) Overrides(ctx context.Context, photoID string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT frame_id, mode FROM frame_overrides WHERE photo_id = ?`, photoID)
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
func ruleClause(f Frame) (string, []any) {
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

// selectClause is the full frame membership test over photos p (hidden is separate).
func selectClause(f Frame) (string, []any) {
	rule, ruleArgs := ruleClause(f)
	clause := `(NOT EXISTS (SELECT 1 FROM frame_overrides o WHERE o.frame_id = ? AND o.photo_id = p.id AND o.mode = 'never')
AND (EXISTS (SELECT 1 FROM frame_overrides o WHERE o.frame_id = ? AND o.photo_id = p.id AND o.mode = 'always') OR ` + rule + `))`
	args := append([]any{f.ID, f.ID}, ruleArgs...)
	return clause, args
}

// ListFramePhotos returns the frame's visible photos, newest first (the frame API).
func (s *Store) ListFramePhotos(ctx context.Context, f Frame, limit int) ([]Photo, error) {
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

// PhotoInFrame reports whether a visible photo is on the frame.
func (s *Store) PhotoInFrame(ctx context.Context, f Frame, photoID string) bool {
	clause, args := selectClause(f)
	var n int
	args = append(args, photoID)
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM photos p WHERE p.hidden = 0 AND `+clause+` AND p.id = ?`, args...).Scan(&n)
	return err == nil && n > 0
}

// CountFramePhotos counts the frame's visible photos.
func (s *Store) CountFramePhotos(ctx context.Context, f Frame) int {
	clause, args := selectClause(f)
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM photos p WHERE p.hidden = 0 AND `+clause, args...).Scan(&n); err != nil {
		return 0
	}
	return n
}

// FrameState is one frame's relationship to a photo.
type FrameState struct {
	Frame     Frame
	RuleMatch bool   // the rule alone selects it (ignoring overrides and Hide)
	Override  string // "", always or never
	Shown     bool   // effective: rule + override (Hide is global and separate)
}

// FrameStates evaluates every frame for one photo.
func (s *Store) FrameStates(ctx context.Context, photoID string) ([]FrameState, error) {
	frames, err := s.Frames(ctx)
	if err != nil {
		return nil, err
	}
	ov, err := s.Overrides(ctx, photoID)
	if err != nil {
		return nil, err
	}
	out := make([]FrameState, 0, len(frames))
	for _, f := range frames {
		rule, args := ruleClause(f)
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM photos p WHERE p.id = ? AND `+rule, append([]any{photoID}, args...)...).Scan(&n); err != nil {
			return nil, err
		}
		st := FrameState{Frame: f, RuleMatch: n > 0, Override: ov[f.ID]}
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

// SetFrameShown makes a photo shown / not shown on a frame by adding the smallest
// override: none when the rule already gives that answer.
func (s *Store) SetFrameShown(ctx context.Context, frameID, photoID string, shown bool) error {
	states, err := s.FrameStates(ctx, photoID)
	if err != nil {
		return err
	}
	for _, st := range states {
		if st.Frame.ID != frameID {
			continue
		}
		mode := ""
		if shown != st.RuleMatch {
			mode = OverrideNever
			if shown {
				mode = OverrideAlways
			}
		}
		return s.SetOverride(ctx, frameID, photoID, mode)
	}
	return ErrNotFound
}
