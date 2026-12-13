package store

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestPragmas(t *testing.T) {
	s := open(t)
	var fk int
	var jm string
	if err := s.db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Errorf("foreign_keys = %d, %v", fk, err)
	}
	if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&jm); err != nil || jm != "wal" {
		t.Errorf("journal_mode = %q, %v", jm, err)
	}
}

func TestSettingsAndToken(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	tok, _ := s.DeviceToken(ctx)
	if !regexp.MustCompile("^[0-9a-f]{64}$").MatchString(tok) {
		t.Fatalf("token %q is not 32 random bytes of hex", tok)
	}
	if err := s.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.DeviceToken(ctx); again != tok {
		t.Error("EnsureDefaults must not rotate an existing token")
	}
	if ns, _ := s.Setting(ctx, SettingNightStart, ""); ns != "21:00" {
		t.Errorf("night_start %q", ns)
	}
	if ne, _ := s.Setting(ctx, SettingNightEnd, ""); ne != "06:00" {
		t.Errorf("night_end %q", ne)
	}
	if s.SlideSeconds(ctx) != 30 || !s.SkipForwarded(ctx) {
		t.Error("defaults: slide 30, skip_forwarded true")
	}
	_ = s.SetSetting(ctx, SettingSlideSeconds, "45")
	_ = s.SetSetting(ctx, SettingSkipForwarded, "false")
	if s.SlideSeconds(ctx) != 45 || s.SkipForwarded(ctx) {
		t.Error("setting updates not read back")
	}
	nt, _ := s.RegenerateToken(ctx)
	if nt == tok {
		t.Error("regenerated token must differ")
	}
	if got, _ := s.DeviceToken(ctx); got != nt {
		t.Error("regenerated token not stored")
	}
	if v, _ := s.Setting(ctx, "missing", "dflt"); v != "dflt" {
		t.Error("default value")
	}
}

func TestWatchedGroups(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if s.GroupEnabled(ctx, "x@g.us") {
		t.Error("unknown group must not be enabled")
	}
	_ = s.UpsertGroup(ctx, WatchedGroup{JID: "b@g.us", Name: "Beta", Enabled: false})
	_ = s.UpsertGroup(ctx, WatchedGroup{JID: "a@g.us", Name: "Alpha", Enabled: true})
	if !s.GroupEnabled(ctx, "a@g.us") || s.GroupEnabled(ctx, "b@g.us") {
		t.Error("enabled flags wrong")
	}
	// Re-upsert with empty name keeps the old name, flips enabled.
	_ = s.UpsertGroup(ctx, WatchedGroup{JID: "b@g.us", Name: "", Enabled: true})
	g, ok, _ := s.Group(ctx, "b@g.us")
	if !ok || g.Name != "Beta" || !g.Enabled {
		t.Errorf("group b: %+v", g)
	}
	list, _ := s.Groups(ctx)
	if len(list) != 2 || list[0].Name != "Alpha" {
		t.Errorf("list %+v", list)
	}
	_ = s.SetGroupName(ctx, "b@g.us", "Beta 2")
	if g, _, _ := s.Group(ctx, "b@g.us"); g.Name != "Beta 2" {
		t.Error("SetGroupName")
	}
}

func mk(id, sha string, taken time.Time) Photo {
	return Photo{ID: id, OrigSHA256: sha, SHA256: "r" + sha, Bytes: 10, Source: "upload", TakenAt: taken}
}

func TestPhotosCRUD(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, id := range []string{"0000000000000001", "0000000000000002", "0000000000000003"} {
		p := mk(id, id+"sha", base.Add(time.Duration(i)*time.Hour))
		if i == 0 {
			p.MsgID, p.GroupJID = "M1", "g@g.us"
		}
		if err := s.InsertPhoto(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	// duplicates
	if err := s.InsertPhoto(ctx, mk("0000000000000009", "0000000000000002sha", base)); !errors.Is(err, ErrDuplicate) {
		t.Errorf("dup sha: %v", err)
	}
	dup := mk("0000000000000008", "fresh", base)
	dup.MsgID, dup.GroupJID = "M1", "g@g.us"
	if err := s.InsertPhoto(ctx, dup); !errors.Is(err, ErrDuplicate) {
		t.Errorf("dup msg: %v", err)
	}
	// NULL msg ids must not collide with each other.
	if err := s.InsertPhoto(ctx, mk("0000000000000007", "another", base)); err != nil {
		t.Errorf("uploads without msg id: %v", err)
	}
	if !s.HasMessage(ctx, "g@g.us", "M1") || s.HasMessage(ctx, "g@g.us", "nope") || !s.HasOriginal(ctx, "another") {
		t.Error("Has* lookups")
	}

	list, _ := s.ListPhotos(ctx, FilterVisible, 0)
	if len(list) != 4 || list[0].ID != "0000000000000003" {
		t.Fatalf("newest-first order wrong: %+v", ids(list))
	}
	if err := s.SetHidden(ctx, "0000000000000003", true); err != nil {
		t.Fatal(err)
	}
	vis, _ := s.ListPhotos(ctx, FilterVisible, 0)
	hid, _ := s.ListPhotos(ctx, FilterHidden, 0)
	all, _ := s.ListPhotos(ctx, FilterAll, 2)
	if len(vis) != 3 || len(hid) != 1 || hid[0].ID != "0000000000000003" || len(all) != 2 {
		t.Errorf("filters: vis=%d hid=%d all(limit2)=%d", len(vis), len(hid), len(all))
	}
	if v, h, _ := s.CountPhotos(ctx); v != 3 || h != 1 {
		t.Errorf("counts %d/%d", v, h)
	}
	if err := s.SetHidden(ctx, "0000000000000003", false); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Photo(ctx, "0000000000000003"); p.Hidden {
		t.Error("restore failed")
	}
	if err := s.SetHidden(ctx, "ffffffffffffffff", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing id: %v", err)
	}
	if _, err := s.Photo(ctx, "ffffffffffffffff"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Photo missing: %v", err)
	}
}

func ids(ps []Photo) []string {
	var o []string
	for _, p := range ps {
		o = append(o, p.ID)
	}
	return o
}
