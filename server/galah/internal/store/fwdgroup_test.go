package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// Upgrading an old database seeds every existing group from the global skip_forwarded
// setting, and does not re-seed on later starts.
func TestMigrateForwardedSeedsFromGlobal(t *testing.T) {
	for _, global := range []string{"true", "false"} {
		ctx := context.Background()
		path := filepath.Join(t.TempDir(), "g.db")
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		_ = s.EnsureDefaults(ctx)
		for _, g := range []string{"1@g.us", "2@g.us"} {
			_ = s.UpsertGroup(ctx, WatchedGroup{JID: g, Enabled: true})
		}
		_ = s.SetSetting(ctx, SettingSkipForwarded, global)
		s.Close()
		// make it look like a database from before the per-group flag
		db, _ := sql.Open("sqlite", DSN(path))
		if _, err := db.Exec("ALTER TABLE watched_groups DROP COLUMN include_forwarded"); err != nil {
			t.Fatal(err)
		}
		db.Close()

		s, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		want := global == "false"
		for _, g := range []string{"1@g.us", "2@g.us"} {
			if got := s.IncludeForwarded(ctx, g); got != want {
				t.Errorf("global skip=%s: %s include=%v want %v", global, g, got, want)
			}
		}
		// a later change of the per-group flag survives a restart
		_ = s.SetIncludeForwarded(ctx, "1@g.us", !want)
		s.Close()
		s, _ = Open(path)
		if got := s.IncludeForwarded(ctx, "1@g.us"); got != !want {
			t.Errorf("restart re-seeded the flag")
		}
		// saving groups (upsert) must not reset the flag
		_ = s.UpsertGroup(ctx, WatchedGroup{JID: "1@g.us", Enabled: true})
		if got := s.IncludeForwarded(ctx, "1@g.us"); got != !want {
			t.Errorf("upsert reset the flag")
		}
		// a brand-new group takes the default
		_ = s.UpsertGroup(ctx, WatchedGroup{JID: "3@g.us", Enabled: true})
		if got := s.IncludeForwarded(ctx, "3@g.us"); got != want {
			t.Errorf("new group include=%v want default %v", got, want)
		}
		s.Close()
	}
}
