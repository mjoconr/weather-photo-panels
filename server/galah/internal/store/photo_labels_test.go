package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func labelStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func addLabelPhoto(t *testing.T, s *Store, id, sender, caption string, taken time.Time) {
	t.Helper()
	err := s.InsertPhoto(context.Background(), Photo{ID: id, MsgID: "m" + id, OrigSHA256: "o" + id, SHA256: "r" + id,
		Source: "whatsapp", Sender: sender, Caption: caption, GroupJID: "1@g.us", TakenAt: taken})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPhotoLabelsAndMeta(t *testing.T) {
	ctx := context.Background()
	s := labelStore(t)
	utc := time.UTC
	taken := time.Date(2026, 2, 12, 3, 0, 0, 0, utc)
	addLabelPhoto(t, s, "00000000000000b1", "Alex", "look at this", taken)

	id, err := s.CreatePhotoLabel(ctx, "  Sam ", "2026-01-01", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreatePhotoLabel(ctx, "sam", "", true); !errors.Is(err, ErrLabelExists) {
		t.Fatalf("case-insensitive duplicate: %v", err)
	}
	if _, err := s.CreatePhotoLabel(ctx, "Alex", "01/02/2026", true); err == nil {
		t.Fatal("bad birth date accepted")
	}

	desc, sender := "First smile", "Sam's dad"
	if err := s.EditPhotoMeta(ctx, "00000000000000b1", PhotoEdit{LabelID: &id, Description: &desc, Sender: &sender}, utc); err != nil {
		t.Fatal(err)
	}
	m, err := s.PhotoMetaOf(ctx, "00000000000000b1")
	if err != nil {
		t.Fatal(err)
	}
	if got := m.FrameCaption(utc); got != "Sam aged 6 weeks \u2014 First smile" {
		t.Fatalf("caption %q", got)
	}
	if m.EffectiveSender() != "Sam's dad" || m.OrigSender != "Alex" {
		t.Fatalf("sender %q orig %q", m.EffectiveSender(), m.OrigSender)
	}

	// clearing the description hides the original comment
	empty := ""
	if err := s.EditPhotoMeta(ctx, "00000000000000b1", PhotoEdit{Description: &empty}, utc); err != nil {
		t.Fatal(err)
	}
	m, _ = s.PhotoMetaOf(ctx, "00000000000000b1")
	if got := m.FrameCaption(utc); got != "Sam aged 6 weeks" {
		t.Fatalf("cleared caption %q", got)
	}

	// re-ingesting the same photo (same original) is a duplicate and leaves edits alone
	err = s.InsertPhoto(ctx, Photo{ID: "00000000000000b9", MsgID: "other", OrigSHA256: "o00000000000000b1", SHA256: "x", Source: "whatsapp", Sender: "Alex", Caption: "look at this"})
	if !errors.Is(err, ErrDuplicate) {
		t.Fatalf("expected duplicate, got %v", err)
	}
	m, _ = s.PhotoMetaOf(ctx, "00000000000000b1")
	if m.LabelID != id || !m.DescriptionSet || m.Description != "" || m.EffectiveSender() != "Sam's dad" {
		t.Fatalf("edits lost after duplicate: %+v", m)
	}

	// photo date change keeps the time of day and changes the age
	if err := s.EditPhotoMeta(ctx, "00000000000000b1", PhotoEdit{TakenDate: "2026-01-03"}, utc); err != nil {
		t.Fatal(err)
	}
	m, _ = s.PhotoMetaOf(ctx, "00000000000000b1")
	if !m.TakenAt.Equal(time.Date(2026, 1, 3, 3, 0, 0, 0, utc)) {
		t.Fatalf("taken_at %v", m.TakenAt)
	}
	if got := m.FrameCaption(utc); got != "Sam aged 2 days" {
		t.Fatalf("dated caption %q", got)
	}

	// show on frame off: description only
	if err := s.UpdatePhotoLabel(ctx, id, "Sam", "2026-01-01", false); err != nil {
		t.Fatal(err)
	}
	m, _ = s.PhotoMetaOf(ctx, "00000000000000b1")
	if got := m.FrameCaption(utc); got != "" {
		t.Fatalf("hidden label caption %q", got)
	}

	// deleting the label clears it from photos
	if err := s.DeletePhotoLabel(ctx, id); err != nil {
		t.Fatal(err)
	}
	m, _ = s.PhotoMetaOf(ctx, "00000000000000b1")
	if m.LabelID != 0 || m.Label != nil {
		t.Fatalf("label not cleared: %+v", m)
	}

	// forwarded flag and label filter
	addLabelPhoto(t, s, "00000000000000b2", "Alex", "", taken)
	if err := s.MarkPhotoForwarded(ctx, "00000000000000b2"); err != nil {
		t.Fatal(err)
	}
	m, _ = s.PhotoMetaOf(ctx, "00000000000000b2")
	if !m.Forwarded {
		t.Fatal("forwarded not recorded")
	}
	lid, _ := s.CreatePhotoLabel(ctx, "Robin", "", true)
	pid := "00000000000000b1"
	_ = pid
	if err := s.EditPhotoMeta(ctx, "00000000000000b1", PhotoEdit{LabelID: &lid}, utc); err != nil {
		t.Fatal(err)
	}
	list, _, err := s.ListPhotosPage(ctx, PhotoQuery{Label: lid}, 10, nil)
	if err != nil || len(list) != 1 || list[0].ID != "00000000000000b1" {
		t.Fatalf("label filter: %v %d", err, len(list))
	}
	list, _, err = s.ListPhotosPage(ctx, PhotoQuery{Label: -1}, 10, nil)
	if err != nil || len(list) != 1 || list[0].ID != "00000000000000b2" {
		t.Fatalf("no-label filter: %v %d", err, len(list))
	}
}
