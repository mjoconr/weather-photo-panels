package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestListPhotosPageKeysetSurvivesHiding(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 25; i++ {
		taken := base.Add(time.Duration(i/5) * time.Hour) // five photos share each timestamp
		if err := s.InsertPhoto(ctx, Photo{ID: fmt.Sprintf("%016x", i), OrigSHA256: fmt.Sprint("o", i), SHA256: "r", Source: "upload", TakenAt: taken, CreatedAt: base}); err != nil {
			t.Fatal(err)
		}
	}
	var seen []string
	var cur *PhotoCursor
	for page := 0; ; page++ {
		list, more, err := s.ListPhotosPage(ctx, PhotoQuery{Filter: FilterVisible}, 7, cur)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range list {
			seen = append(seen, p.ID)
		}
		if page == 0 { // hiding a photo already shown must not shift the next page
			_ = s.SetHidden(ctx, list[0].ID, true)
		}
		if !more {
			break
		}
		c := CursorOf(list[len(list)-1])
		round, ok := ParsePhotoCursor(c.String())
		if !ok || round != c {
			t.Fatalf("cursor round trip %v -> %v", c, round)
		}
		cur = &round
	}
	if len(seen) != 25 {
		t.Fatalf("saw %d photos: %v", len(seen), seen)
	}
	uniq := map[string]bool{}
	for _, id := range seen {
		uniq[id] = true
	}
	if len(uniq) != 25 {
		t.Errorf("repeated photos: %v", seen)
	}
	if h, more, _ := s.ListPhotosPage(ctx, PhotoQuery{Filter: FilterHidden}, 10, nil); len(h) != 1 || more {
		t.Errorf("hidden list %d more=%v", len(h), more)
	}
	for _, bad := range []string{"", "1.2", "x.2.id", "1.y.id", "1.2."} {
		if _, ok := ParsePhotoCursor(bad); ok {
			t.Errorf("cursor %q accepted", bad)
		}
	}
}
