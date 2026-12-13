package store

import (
	"context"
	"errors"
	"math/bits"
	"time"
)

// Signature is a photo's perceptual fingerprint: a 64-bit difference hash of the decoded,
// EXIF-oriented image plus its mean colour. The hash ignores brightness and compression;
// the colour guards the one case it cannot tell apart (flat images of different colours).
type Signature struct {
	Hash  uint64
	Color uint32 // r<<16 | g<<8 | b
}

// ColorTolerance is the largest per-channel mean-colour difference still considered "the
// same photo" (recompression and resizing move it by a few levels at most).
const ColorTolerance = 40

// Hamming is the number of differing bits between two hashes.
func Hamming(a, b uint64) int { return bits.OnesCount64(a ^ b) }

// ColorDiff is the largest per-channel difference between two packed colours.
func ColorDiff(a, b uint32) int {
	m := 0
	for shift := uint(0); shift < 24; shift += 8 {
		x, y := int(a>>shift&0xff), int(b>>shift&0xff)
		d := x - y
		if d < 0 {
			d = -d
		}
		if d > m {
			m = d
		}
	}
	return m
}

// NearestSignature finds the stored photo closest to sig (smallest Hamming distance among
// photos whose mean colour is within ColorTolerance). ok is false when nothing qualifies.
func (s *Store) NearestSignature(ctx context.Context, sig Signature) (id string, dist int, ok bool) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, phash, COALESCE(phash_color, 0) FROM photos WHERE phash IS NOT NULL`)
	if err != nil {
		return "", 0, false
	}
	defer rows.Close()
	best := 65
	for rows.Next() {
		var pid string
		var h int64
		var c int64
		if err := rows.Scan(&pid, &h, &c); err != nil {
			return "", 0, false
		}
		if ColorDiff(sig.Color, uint32(c)) > ColorTolerance {
			continue
		}
		if d := Hamming(sig.Hash, uint64(h)); d < best {
			best, id = d, pid
		}
	}
	return id, best, id != ""
}

// SetSignature stores a photo's fingerprint.
func (s *Store) SetSignature(ctx context.Context, id string, sig Signature) error {
	return s.mustAffect(s.db.ExecContext(ctx, `UPDATE photos SET phash = ?, phash_color = ? WHERE id = ?`, int64(sig.Hash), int64(sig.Color), id))
}

// PhotosWithoutSignature returns up to limit photos that still need a fingerprint.
func (s *Store) PhotosWithoutSignature(ctx context.Context, limit int) ([]Photo, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+photoCols+` FROM photos p WHERE phash IS NULL ORDER BY taken_at, created_at, id LIMIT ?`, limit)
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

// FlagPossibleDup marks id as a possible duplicate of other (distance dist).
func (s *Store) FlagPossibleDup(ctx context.Context, id, other string, dist int) error {
	return s.mustAffect(s.db.ExecContext(ctx, `UPDATE photos SET dup_of = ?, dup_dist = ?, dup_state = 'possible' WHERE id = ? AND dup_state = ''`, other, dist, id))
}

// DupPair is a flagged photo and the photo it may duplicate.
type DupPair struct {
	Photo Photo // the newer, flagged one
	Other Photo // what it resembles
	Dist  int
}

// PossibleDuplicates lists unresolved pairs, newest flagged first.
func (s *Store) PossibleDuplicates(ctx context.Context) ([]DupPair, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+photoCols+` FROM photos p WHERE dup_state = 'possible' ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	var flagged []Photo
	for rows.Next() {
		p, err := scanPhoto(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		flagged = append(flagged, p)
	}
	rows.Close()
	var out []DupPair
	for _, p := range flagged {
		o, err := s.Photo(ctx, p.DupOf)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				_ = s.KeepBoth(ctx, p.ID)
				continue
			}
			return nil, err
		}
		out = append(out, DupPair{Photo: p, Other: o, Dist: p.DupDist})
	}
	return out, nil
}

// CountPossibleDuplicates counts unresolved pairs.
func (s *Store) CountPossibleDuplicates(ctx context.Context) int {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM photos WHERE dup_state = 'possible'`).Scan(&n); err != nil {
		return 0
	}
	return n
}

// KeepBoth resolves a possible duplicate as "they are different photos".
func (s *Store) KeepBoth(ctx context.Context, id string) error {
	return s.mustAffect(s.db.ExecContext(ctx, `UPDATE photos SET dup_state = 'kept' WHERE id = ? AND dup_state = 'possible'`, id))
}

// MergePhotos keeps one photo and hides the other, copying the hidden one's sources onto
// the kept photo so every frame that matched either still shows it. The hidden photo keeps
// its own sources, so Restore simply brings it back.
func (s *Store) MergePhotos(ctx context.Context, keepID, dropID string) error {
	if keepID == dropID {
		return errors.New("cannot merge a photo into itself")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO photo_sources
(photo_id, chat_jid, chat_type, chat_name, sender_jid, sender_name, sender_key, msg_id, account_jid, file_sha256, taken_at, created_at)
SELECT ?, chat_jid, chat_type, chat_name, sender_jid, sender_name, sender_key, msg_id, account_jid, file_sha256, taken_at, created_at
FROM photo_sources src WHERE src.photo_id = ? AND NOT EXISTS (SELECT 1 FROM photo_sources k WHERE k.photo_id = ?
  AND k.chat_jid = src.chat_jid AND k.msg_id = src.msg_id AND k.sender_key = src.sender_key AND k.chat_type = src.chat_type)`, keepID, dropID, keepID); err != nil {
		return err
	}
	if err := s.mustAffect(tx.ExecContext(ctx, `UPDATE photos SET hidden = 1, dup_state = 'merged', dup_of = ? WHERE id = ?`, keepID, dropID)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE photos SET dup_state = 'kept' WHERE id = ? AND dup_state = 'possible'`, keepID); err != nil {
		return err
	}
	return tx.Commit()
}

var _ = time.Now

// ResetSignatures forgets every fingerprint so the background backfill recomputes them
// (needed if the hash algorithm ever changes).
func (s *Store) ResetSignatures(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE photos SET phash = NULL, phash_color = NULL`)
	return err
}
