package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func tableNames(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type IN ('table','index') AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		out = append(out, n)
	}
	return out
}

func hasName(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// TestMigrationFromFramesDatabase turns a populated database back into the old
// "frames" schema (as a live galah database looked before the Feeds rename), then
// opens it with the new code and checks every feed, rule, override, token, paired
// panel and panel report survives, twice (the migration is idempotent).
func TestMigrationFromFramesDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "live.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	ins(t, s, "a", gFam, "Ann", "ann@lid")
	ins(t, s, "b", gKids, "Bob", "bob@lid")
	ins(t, s, "u", "", "", "")
	main, _ := s.FirstFeed(ctx)
	kitchen, err := s.CreateFeed(ctx, "Kitchen feed")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetFeedRules(ctx, kitchen.ID, false, true, []string{gKids}, []string{"name:bob"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetOverride(ctx, kitchen.ID, "a", OverrideAlways); err != nil {
		t.Fatal(err)
	}
	if err := s.SetOverride(ctx, main.ID, "b", OverrideNever); err != nil {
		t.Fatal(err)
	}
	pair := func(device, board, feed, label string) string {
		p, err := s.StartPairing(ctx, device, board)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ApprovePairing(ctx, p.ID, feed, label); err != nil {
			t.Fatal(err)
		}
		res, err := s.PollPairing(ctx, p.ID, p.PollSecret)
		if err != nil || res.Token == "" {
			t.Fatalf("poll: %+v %v", res, err)
		}
		return res.Token
	}
	livingTok := pair("aabbccddeeff", "jc1060p470", main.ID, "Living room")
	kitchenTok := pair("112233445566", "jc8012p4a1", kitchen.ID, "Kitchen")
	// one request still waiting for approval, and one revoked panel
	waiting, err := s.StartPairing(ctx, "665544332211", "jc8012p4a1")
	if err != nil {
		t.Fatal(err)
	}
	revokedTok := pair("ffeeddccbbaa", "jc1060p470", main.ID, "Old panel")
	for _, pt := range mustPanels(t, s) {
		if pt.Label == "Old panel" {
			if err := s.RevokePanelToken(ctx, pt.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, d := range []FirmwareDevice{
		{FeedID: main.ID, Board: "jc1060p470", Device: "aabbccddeeff", Version: "v1", Channel: "stable"},
		{FeedID: kitchen.ID, Board: "jc8012p4a1", Device: "112233445566", Version: "v2", Channel: "test"},
		{FeedID: main.ID, Board: "jc1060p470", Device: "", Version: "v0", Channel: "stable"},
	} {
		if err := s.RecordDevice(ctx, d); err != nil {
			t.Fatal(err)
		}
	}

	wantFeeds, _ := s.Feeds(ctx)
	wantPanels := withoutLastSeen(mustPanels(t, s))
	wantDevices, _ := s.FirmwareDevices(ctx)
	kitchen, _, _ = s.Feed(ctx, kitchen.ID) // reload with its rules
	wantKitchen := feedPhotoIDs(t, s, kitchen)
	wantMain := feedPhotoIDs(t, s, main)
	if len(wantKitchen) < 2 || !reflect.DeepEqual(wantMain, []string{"a", "u"}) {
		t.Fatalf("unexpected sample selection: kitchen %v main %v", wantKitchen, wantMain)
	}
	s.Close()

	// rewrite the schema to the old "frames" names, exactly as the previous galah made it
	db, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`ALTER TABLE feeds RENAME TO frames`,
		`ALTER TABLE feed_chats RENAME TO frame_chats`,
		`ALTER TABLE feed_senders RENAME TO frame_senders`,
		`ALTER TABLE feed_overrides RENAME TO frame_overrides`,
		`ALTER TABLE frame_chats RENAME COLUMN feed_id TO frame_id`,
		`ALTER TABLE frame_senders RENAME COLUMN feed_id TO frame_id`,
		`ALTER TABLE frame_overrides RENAME COLUMN feed_id TO frame_id`,
		`ALTER TABLE panel_tokens RENAME COLUMN feed_id TO frame_id`,
		`ALTER TABLE pairing_requests RENAME COLUMN feed_id TO frame_id`,
		`ALTER TABLE firmware_devices RENAME COLUMN feed_id TO frame_id`,
		`DROP INDEX IF EXISTS panel_tokens_feed_idx`,
		`CREATE INDEX IF NOT EXISTS panel_tokens_frame_idx ON panel_tokens (frame_id)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	names := tableNames(t, db)
	if !hasName(names, "frames") || hasName(names, "feeds") {
		t.Fatalf("old schema not prepared: %v", names)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM frame_overrides`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("old overrides: %d %v", n, err)
	}
	db.Close()

	for i := 0; i < 2; i++ {
		s, err = Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		names := tableNames(t, s.db)
		for _, old := range []string{"frames", "frame_chats", "frame_senders", "frame_overrides", "panel_tokens_frame_idx"} {
			if hasName(names, old) {
				t.Errorf("open %d: old name %s still present: %v", i, old, names)
			}
		}
		for _, nw := range []string{"feeds", "feed_chats", "feed_senders", "feed_overrides", "panel_tokens_feed_idx"} {
			if !hasName(names, nw) {
				t.Errorf("open %d: %s missing: %v", i, nw, names)
			}
		}
		for _, table := range []string{"feed_chats", "feed_senders", "feed_overrides", "panel_tokens", "pairing_requests", "firmware_devices"} {
			var c int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = 'frame_id'`, table).Scan(&c); err != nil || c != 0 {
				t.Errorf("open %d: %s still has frame_id (%d, %v)", i, table, c, err)
			}
		}
		gotFeeds, _ := s.Feeds(ctx)
		if !reflect.DeepEqual(gotFeeds, wantFeeds) {
			t.Errorf("open %d: feeds changed:\n got %+v\nwant %+v", i, gotFeeds, wantFeeds)
		}
		if got := withoutLastSeen(mustPanels(t, s)); !reflect.DeepEqual(got, wantPanels) {
			t.Errorf("open %d: panels changed:\n got %+v\nwant %+v", i, got, wantPanels)
		}
		gotDevices, _ := s.FirmwareDevices(ctx)
		if len(gotDevices) != len(wantDevices) {
			t.Errorf("open %d: firmware device rows %d, want %d", i, len(gotDevices), len(wantDevices))
		}
		for tok, want := range map[string]string{main.Token: main.ID, kitchen.Token: kitchen.ID, livingTok: main.ID, kitchenTok: kitchen.ID} {
			if f, ok := s.FeedForToken(ctx, tok); !ok || f.ID != want {
				t.Errorf("open %d: token maps to %+v %v, want feed %s", i, f, ok, want)
			}
		}
		if _, ok := s.FeedForToken(ctx, revokedTok); ok {
			t.Errorf("open %d: revoked panel token works again", i)
		}
		if k, ok, _ := s.Feed(ctx, kitchen.ID); !ok || !reflect.DeepEqual(feedPhotoIDs(t, s, k), wantKitchen) {
			t.Errorf("open %d: kitchen feed photos changed: %v want %v (%+v)", i, feedPhotoIDs(t, s, k), wantKitchen, k)
		}
		if m, ok, _ := s.Feed(ctx, main.ID); !ok || !reflect.DeepEqual(feedPhotoIDs(t, s, m), wantMain) {
			t.Errorf("open %d: main feed photos changed: %v want %v", i, feedPhotoIDs(t, s, m), wantMain)
		}
		if ov, _ := s.Overrides(ctx, "a"); ov[kitchen.ID] != OverrideAlways {
			t.Errorf("open %d: always override lost: %v", i, ov)
		}
		if ov, _ := s.Overrides(ctx, "b"); ov[main.ID] != OverrideNever {
			t.Errorf("open %d: never override lost: %v", i, ov)
		}
		if pend, _ := s.PendingPairs(ctx); len(pend) != 1 || pend[0].ID != waiting.ID {
			t.Errorf("open %d: waiting pairing request lost: %+v", i, pend)
		}
		var fk []string
		rows, err := s.db.Query(`SELECT "table" FROM pragma_foreign_key_check`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var tb string
			_ = rows.Scan(&tb)
			fk = append(fk, tb)
		}
		rows.Close()
		if len(fk) > 0 {
			t.Errorf("open %d: foreign key violations: %v", i, fk)
		}
		s.Close()
	}
}

// TestFreshDatabaseUsesFeedNames: a brand-new database gets the feeds schema directly.
func TestFreshDatabaseUsesFeedNames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnsureDefaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	names := tableNames(t, s.db)
	for _, old := range []string{"frames", "frame_chats", "frame_senders", "frame_overrides"} {
		if hasName(names, old) {
			t.Errorf("fresh database has %s: %v", old, names)
		}
	}
	if feeds, _ := s.Feeds(context.Background()); len(feeds) != 1 || feeds[0].Name != "Main feed" {
		t.Errorf("fresh feeds: %+v", feeds)
	}
}

func withoutLastSeen(ps []PanelToken) []PanelToken {
	out := append([]PanelToken(nil), ps...)
	for i := range out {
		out[i].LastSeenAt = out[i].CreatedAt
	}
	return out
}

func mustPanels(t *testing.T, s *Store) []PanelToken {
	t.Helper()
	p, err := s.PanelTokens(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func feedPhotoIDs(t *testing.T, s *Store, f Feed) []string {
	t.Helper()
	ps, err := s.ListFeedPhotos(context.Background(), f, 0)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range ps {
		ids = append(ids, p.ID)
	}
	sort.Strings(ids)
	return ids
}

func TestRenamePanelStore(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	first, _ := s.FirstFeed(ctx)
	p, _ := s.StartPairing(ctx, "aabbccddeeff", "jc1060p470")
	if err := s.ApprovePairing(ctx, p.ID, first.ID, "Kichen"); err != nil {
		t.Fatal(err)
	}
	res, _ := s.PollPairing(ctx, p.ID, p.PollSecret)
	panels := mustPanels(t, s)
	if len(panels) != 1 {
		t.Fatalf("panels: %+v", panels)
	}
	id := panels[0].ID
	if err := s.RenamePanel(ctx, id, "  Kitchen  "); err != nil {
		t.Fatal(err)
	}
	if got := mustPanels(t, s)[0]; got.Label != "Kitchen" || got.FeedID != first.ID {
		t.Fatalf("after rename: %+v", got)
	}
	if f, ok := s.FeedForToken(ctx, res.Token); !ok || f.ID != first.ID {
		t.Fatalf("token after rename: %+v %v", f, ok)
	}
	for _, blank := range []string{"", "   ", "\t\n"} {
		if err := s.RenamePanel(ctx, id, blank); err != ErrEmptyPanelLabel {
			t.Errorf("blank %q: %v", blank, err)
		}
	}
	if got := mustPanels(t, s)[0]; got.Label != "Kitchen" {
		t.Fatalf("blank rename changed label: %+v", got)
	}
	if err := s.RenamePanel(ctx, "nosuchpanel", "Anything"); err != ErrNotFound {
		t.Errorf("unknown id: %v", err)
	}
}
