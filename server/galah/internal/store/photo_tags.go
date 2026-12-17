package store

// Photo tags: optional condition and daypart labels, set on manual uploads
// (for example the 7" weather panel's photos: condition "clear", daypart
// "dawn"). Kept in their own table so older binaries ignore them.

import (
	"context"
	"database/sql"
	"errors"
)

const schemaPhotoTags = `
CREATE TABLE IF NOT EXISTS photo_tags (
	photo_id  TEXT PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE,
	condition TEXT NOT NULL DEFAULT '',
	daypart   TEXT NOT NULL DEFAULT ''
);
`

func (s *Store) migratePhotoTags(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, schemaPhotoTags)
	return err
}

// SetPhotoTags stores a photo's condition and daypart. Empty values leave the
// stored value as it is.
func (s *Store) SetPhotoTags(ctx context.Context, photoID, condition, daypart string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO photo_tags (photo_id, condition, daypart) VALUES (?,?,?)
ON CONFLICT(photo_id) DO UPDATE SET
  condition = CASE WHEN excluded.condition <> '' THEN excluded.condition ELSE photo_tags.condition END,
  daypart   = CASE WHEN excluded.daypart <> '' THEN excluded.daypart ELSE photo_tags.daypart END`,
		photoID, condition, daypart)
	return err
}

// PhotoTags returns a photo's condition and daypart ("" when unset).
func (s *Store) PhotoTags(ctx context.Context, photoID string) (condition, daypart string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT condition, daypart FROM photo_tags WHERE photo_id = ?`, photoID).Scan(&condition, &daypart)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return condition, daypart, err
}

// AllPhotoTags returns condition and daypart for every tagged photo.
func (s *Store) AllPhotoTags(ctx context.Context) (map[string][2]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT photo_id, condition, daypart FROM photo_tags`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][2]string{}
	for rows.Next() {
		var id, c, d string
		if err := rows.Scan(&id, &c, &d); err != nil {
			return nil, err
		}
		out[id] = [2]string{c, d}
	}
	return out, rows.Err()
}

// ReplacePhotoTags sets a photo's condition and daypart exactly ("" clears one).
// With both empty the photo leaves the weather library.
func (s *Store) ReplacePhotoTags(ctx context.Context, photoID, condition, daypart string) error {
	if _, err := s.Photo(ctx, photoID); err != nil {
		return err
	}
	if condition == "" && daypart == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM photo_tags WHERE photo_id = ?`, photoID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO photo_tags (photo_id, condition, daypart) VALUES (?,?,?)
ON CONFLICT(photo_id) DO UPDATE SET condition = excluded.condition, daypart = excluded.daypart`,
		photoID, condition, daypart)
	return err
}

// CountFrameWeatherPhotos counts the visible weather-library photos a frame shows.
func (s *Store) CountFrameWeatherPhotos(ctx context.Context, f Frame) int {
	clause, args := selectClause(f)
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM photos p WHERE p.hidden = 0 AND `+weatherSQL+` AND `+clause, args...).Scan(&n); err != nil {
		return 0
	}
	return n
}
