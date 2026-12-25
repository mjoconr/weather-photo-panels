package store

// Primary photo labels (for example a child's name, with an optional birth date so the
// frame can say "<Name> aged 6 weeks") and per-photo manual metadata edits: an edited
// description, a sender override and the forwarded flag. Kept in their own tables so
// older binaries ignore them, and kept apart from photo_tags (the weather library).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const schemaPhotoLabels = `
CREATE TABLE IF NOT EXISTS photo_labels (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	name          TEXT NOT NULL COLLATE NOCASE UNIQUE,
	birth_date    TEXT NOT NULL DEFAULT '',
	show_on_frame INTEGER NOT NULL DEFAULT 1,
	created_at    INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS photo_meta (
	photo_id        TEXT PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE,
	label_id        INTEGER REFERENCES photo_labels(id) ON DELETE SET NULL,
	description     TEXT,
	sender_override TEXT,
	forwarded       INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS photo_meta_label_idx ON photo_meta (label_id) WHERE label_id IS NOT NULL;
`

func (s *Store) migratePhotoLabels(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, schemaPhotoLabels)
	return err
}

// Limits for label names and edited text.
const (
	MaxLabelName   = 40
	MaxDescription = 300
	MaxSender      = 80
)

// ErrLabelExists is returned when a label name is already used (case-insensitively).
var ErrLabelExists = errors.New("a label with that name already exists")

// ErrBadInput is returned for invalid label or metadata input; its message is shown to the admin.
type ErrBadInput string

func (e ErrBadInput) Error() string { return string(e) }

// PhotoLabel is one reusable primary label.
type PhotoLabel struct {
	ID          int64
	Name        string
	BirthDate   string // YYYY-MM-DD or ""
	ShowOnFrame bool
	CreatedAt   time.Time
	Photos      int // photos carrying this label (filled by ListPhotoLabels)
}

func cleanLabelName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		return "", ErrBadInput("Enter a label name.")
	}
	if utf8.RuneCountInString(name) > MaxLabelName {
		return "", ErrBadInput(fmt.Sprintf("Label names can be at most %d characters.", MaxLabelName))
	}
	return name, nil
}

func cleanBirthDate(d string) (string, error) {
	d = strings.TrimSpace(d)
	if d == "" {
		return "", nil
	}
	if _, err := time.Parse("2006-01-02", d); err != nil {
		return "", ErrBadInput("Birth date must be a date like 2026-01-31.")
	}
	return d, nil
}

func labelErr(err error) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return ErrLabelExists
	}
	return err
}

// CreatePhotoLabel adds a label. birthDate is "" or YYYY-MM-DD.
func (s *Store) CreatePhotoLabel(ctx context.Context, name, birthDate string, showOnFrame bool) (int64, error) {
	name, err := cleanLabelName(name)
	if err != nil {
		return 0, err
	}
	birthDate, err = cleanBirthDate(birthDate)
	if err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO photo_labels (name, birth_date, show_on_frame, created_at) VALUES (?,?,?,?)`,
		name, birthDate, b2i(showOnFrame), time.Now().Unix())
	if err != nil {
		return 0, labelErr(err)
	}
	return res.LastInsertId()
}

// UpdatePhotoLabel changes a label's name, birth date and show-on-frame flag.
func (s *Store) UpdatePhotoLabel(ctx context.Context, id int64, name, birthDate string, showOnFrame bool) error {
	name, err := cleanLabelName(name)
	if err != nil {
		return err
	}
	birthDate, err = cleanBirthDate(birthDate)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE photo_labels SET name = ?, birth_date = ?, show_on_frame = ? WHERE id = ?`,
		name, birthDate, b2i(showOnFrame), id)
	if err != nil {
		return labelErr(err)
	}
	return s.mustAffect(res, nil)
}

// DeletePhotoLabel removes a label; photos carrying it lose it (label_id becomes NULL).
func (s *Store) DeletePhotoLabel(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Clear by hand as well, in case foreign keys were ever off for this connection.
	if _, err := tx.ExecContext(ctx, `UPDATE photo_meta SET label_id = NULL WHERE label_id = ?`, id); err != nil {
		return err
	}
	if err := s.mustAffect(tx.ExecContext(ctx, `DELETE FROM photo_labels WHERE id = ?`, id)); err != nil {
		return err
	}
	return tx.Commit()
}

// PhotoLabel fetches one label.
func (s *Store) PhotoLabel(ctx context.Context, id int64) (PhotoLabel, error) {
	var l PhotoLabel
	var show int
	var created int64
	err := s.db.QueryRowContext(ctx, `SELECT id, name, birth_date, show_on_frame, created_at FROM photo_labels WHERE id = ?`, id).
		Scan(&l.ID, &l.Name, &l.BirthDate, &show, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return l, ErrNotFound
	}
	l.ShowOnFrame, l.CreatedAt = show != 0, time.Unix(created, 0)
	return l, err
}

// ListPhotoLabels lists every label by name, with how many photos carry it.
func (s *Store) ListPhotoLabels(ctx context.Context) ([]PhotoLabel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT l.id, l.name, l.birth_date, l.show_on_frame, l.created_at,
  (SELECT COUNT(*) FROM photo_meta m WHERE m.label_id = l.id)
FROM photo_labels l ORDER BY l.name COLLATE NOCASE, l.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PhotoLabel
	for rows.Next() {
		var l PhotoLabel
		var show int
		var created int64
		if err := rows.Scan(&l.ID, &l.Name, &l.BirthDate, &show, &created, &l.Photos); err != nil {
			return nil, err
		}
		l.ShowOnFrame, l.CreatedAt = show != 0, time.Unix(created, 0)
		out = append(out, l)
	}
	return out, rows.Err()
}

// PhotoMeta is a photo's manual metadata and label, as stored.
type PhotoMeta struct {
	PhotoID        string
	LabelID        int64 // 0 = none
	Label          *PhotoLabel
	DescriptionSet bool   // description was edited by hand (even to "")
	Description    string // the edited description
	SenderSet      bool   // sender override was set (even to "")
	SenderOverride string
	Forwarded      bool
	OrigCaption    string
	OrigSender     string
	TakenAt        time.Time
}

// EffectiveDescription is the edited description, else the WhatsApp/upload caption.
func (m PhotoMeta) EffectiveDescription() string {
	if m.DescriptionSet {
		return m.Description
	}
	return m.OrigCaption
}

// EffectiveSender is the sender override, else the original sender.
func (m PhotoMeta) EffectiveSender() string {
	if m.SenderSet {
		return m.SenderOverride
	}
	return m.OrigSender
}

// FrameCaption is the caption text the frame shows for this photo.
func (m PhotoMeta) FrameCaption(loc *time.Location) string {
	desc := strings.TrimSpace(m.EffectiveDescription())
	if m.Label == nil || !m.Label.ShowOnFrame {
		return desc
	}
	prefix := LabelAgeText(m.Label.Name, m.Label.BirthDate, m.TakenAt, loc)
	if desc == "" {
		return prefix
	}
	return prefix + " — " + desc
}

const metaSelect = `SELECT p.id, p.caption, p.sender, p.taken_at,
  m.label_id, m.description, m.sender_override, COALESCE(m.forwarded, 0),
  l.id, l.name, l.birth_date, l.show_on_frame
FROM photos p
LEFT JOIN photo_meta m ON m.photo_id = p.id
LEFT JOIN photo_labels l ON l.id = m.label_id`

func scanMeta(rows interface{ Scan(...any) error }) (PhotoMeta, error) {
	var m PhotoMeta
	var taken int64
	var labelID, lid sql.NullInt64
	var desc, snd, lname, lbirth sql.NullString
	var lshow sql.NullInt64
	var fwd int
	err := rows.Scan(&m.PhotoID, &m.OrigCaption, &m.OrigSender, &taken, &labelID, &desc, &snd, &fwd,
		&lid, &lname, &lbirth, &lshow)
	if err != nil {
		return m, err
	}
	m.TakenAt = time.Unix(taken, 0).UTC()
	m.LabelID = labelID.Int64
	m.DescriptionSet, m.Description = desc.Valid, desc.String
	m.SenderSet, m.SenderOverride = snd.Valid, snd.String
	m.Forwarded = fwd != 0
	if lid.Valid {
		m.Label = &PhotoLabel{ID: lid.Int64, Name: lname.String, BirthDate: lbirth.String, ShowOnFrame: lshow.Int64 != 0}
	}
	return m, nil
}

// PhotoMetaOf returns one photo's metadata (ErrNotFound when the photo does not exist).
func (s *Store) PhotoMetaOf(ctx context.Context, photoID string) (PhotoMeta, error) {
	m, err := scanMeta(s.db.QueryRowContext(ctx, metaSelect+` WHERE p.id = ?`, photoID))
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// AllPhotoMeta returns metadata for every photo, keyed by photo id.
func (s *Store) AllPhotoMeta(ctx context.Context) (map[string]PhotoMeta, error) {
	rows, err := s.db.QueryContext(ctx, metaSelect)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]PhotoMeta{}
	for rows.Next() {
		m, err := scanMeta(rows)
		if err != nil {
			return nil, err
		}
		out[m.PhotoID] = m
	}
	return out, rows.Err()
}

// PhotoEdit is a manual metadata change. Nil pointers leave that field as it is.
type PhotoEdit struct {
	LabelID     *int64  // 0 clears the label
	Description *string // the new description ("" clears it)
	Sender      *string // sender override; "" goes back to the original sender
	TakenDate   string  // "" leaves the date; otherwise YYYY-MM-DD, keeping the time of day
}

func ensureMetaRow(ctx context.Context, tx *sql.Tx, photoID string) error {
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO photo_meta (photo_id) VALUES (?)`, photoID)
	return err
}

// EditPhotoMeta applies manual edits to one photo. Re-ingesting the same photo never
// touches these (duplicates only add sources), so edits stick.
func (s *Store) EditPhotoMeta(ctx context.Context, photoID string, e PhotoEdit, loc *time.Location) error {
	if loc == nil {
		loc = time.UTC
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var taken int64
	if err := tx.QueryRowContext(ctx, `SELECT taken_at FROM photos WHERE id = ?`, photoID).Scan(&taken); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if err := ensureMetaRow(ctx, tx, photoID); err != nil {
		return err
	}
	if e.LabelID != nil {
		if *e.LabelID == 0 {
			_, err = tx.ExecContext(ctx, `UPDATE photo_meta SET label_id = NULL WHERE photo_id = ?`, photoID)
		} else {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM photo_labels WHERE id = ?`, *e.LabelID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return ErrBadInput("No such label.")
			}
			_, err = tx.ExecContext(ctx, `UPDATE photo_meta SET label_id = ? WHERE photo_id = ?`, *e.LabelID, photoID)
		}
		if err != nil {
			return err
		}
	}
	if e.Description != nil {
		d := strings.TrimSpace(*e.Description)
		if utf8.RuneCountInString(d) > MaxDescription {
			return ErrBadInput(fmt.Sprintf("Descriptions can be at most %d characters.", MaxDescription))
		}
		if _, err := tx.ExecContext(ctx, `UPDATE photo_meta SET description = ? WHERE photo_id = ?`, d, photoID); err != nil {
			return err
		}
	}
	if e.Sender != nil {
		v := strings.Join(strings.Fields(*e.Sender), " ")
		if utf8.RuneCountInString(v) > MaxSender {
			return ErrBadInput(fmt.Sprintf("Sender names can be at most %d characters.", MaxSender))
		}
		if v == "" {
			_, err = tx.ExecContext(ctx, `UPDATE photo_meta SET sender_override = NULL WHERE photo_id = ?`, photoID)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE photo_meta SET sender_override = ? WHERE photo_id = ?`, v, photoID)
		}
		if err != nil {
			return err
		}
	}
	if d := strings.TrimSpace(e.TakenDate); d != "" {
		day, err := time.ParseInLocation("2006-01-02", d, loc)
		if err != nil {
			return ErrBadInput("Photo date must be a date like 2026-01-31.")
		}
		old := time.Unix(taken, 0).In(loc)
		nt := time.Date(day.Year(), day.Month(), day.Day(), old.Hour(), old.Minute(), old.Second(), 0, loc)
		if _, err := tx.ExecContext(ctx, `UPDATE photos SET taken_at = ? WHERE id = ?`, nt.Unix(), photoID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ResetPhotoDescription makes the photo use its original caption again.
func (s *Store) ResetPhotoDescription(ctx context.Context, photoID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE photo_meta SET description = NULL WHERE photo_id = ?`, photoID)
	return err
}

// MarkPhotoForwarded records that a newly ingested WhatsApp photo was forwarded.
func (s *Store) MarkPhotoForwarded(ctx context.Context, photoID string) error {
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO photo_meta (photo_id) VALUES (?)`, photoID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE photo_meta SET forwarded = 1 WHERE photo_id = ?`, photoID)
	return err
}
