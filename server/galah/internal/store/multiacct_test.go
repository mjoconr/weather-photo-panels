package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

const (
	acctA = "61400000001@s.whatsapp.net"
	acctB = "61400000002@s.whatsapp.net"
)

// A database from before multi-account keeps every group and its settings; the rows are
// legacy rows until the first account adopts them.
func TestMigrateGroupsToAccounts(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "g.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.EnsureDefaults(ctx)
	_ = s.UpsertGroup(ctx, WatchedGroup{JID: "1@g.us", Name: "Group One", Enabled: true})
	_ = s.UpsertGroup(ctx, WatchedGroup{JID: "2@g.us", Name: "Group Two", Enabled: true})
	_ = s.SetIncludeForwarded(ctx, "2@g.us", true)
	_ = s.UpsertGroup(ctx, WatchedGroup{JID: "3@g.us", Name: "Unticked", Enabled: false})
	s.Close()
	// back to the old single-account table
	db, _ := sql.Open("sqlite", DSN(path))
	for _, q := range []string{
		"CREATE TABLE wg_old (jid TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 0, include_forwarded INTEGER NOT NULL DEFAULT 0)",
		"INSERT INTO wg_old SELECT jid, name, enabled, include_forwarded FROM watched_groups",
		"DROP TABLE watched_groups",
		"ALTER TABLE wg_old RENAME TO watched_groups",
		"DROP TABLE IF EXISTS accounts",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	db.Close()

	for run := 0; run < 2; run++ { // migration is idempotent across restarts
		s, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		gs, _ := s.Groups(ctx)
		if len(gs) != 3 {
			t.Fatalf("run %d: groups %+v", run, gs)
		}
		for _, g := range gs {
			if run == 0 && g.Account != "" {
				t.Errorf("legacy row should have no account yet: %+v", g)
			}
		}
		if !s.GroupEnabled(ctx, "1@g.us") || !s.GroupEnabledFor(ctx, acctA, "2@g.us") || s.GroupEnabled(ctx, "3@g.us") {
			t.Errorf("run %d: ticks changed", run)
		}
		if s.IncludeForwarded(ctx, "1@g.us") || !s.IncludeForwarded(ctx, "2@g.us") {
			t.Errorf("run %d: forwarded flags changed", run)
		}
		if accs, _ := s.Accounts(ctx); len(accs) != 0 {
			t.Errorf("accounts should start empty: %+v", accs)
		}
		if run == 0 {
			n, err := s.AdoptLegacyGroups(ctx, acctA)
			if err != nil || n != 3 {
				t.Fatalf("adopt: %d %v", n, err)
			}
		}
		gs, _ = s.Groups(ctx)
		for _, g := range gs {
			if g.Account != acctA {
				t.Errorf("after adoption: %+v", g)
			}
		}
		if g, ok, _ := s.GroupFor(ctx, acctA, "2@g.us"); !ok || !g.Enabled || !g.IncludeForwarded || g.Name != "Group Two" {
			t.Errorf("adopted settings changed: %+v", g)
		}
		if g, _, _ := s.GroupFor(ctx, acctA, "3@g.us"); g.Enabled {
			t.Errorf("unticked group became ticked: %+v", g)
		}
		s.Close()
	}
}

func TestGroupSettingsArePerAccount(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_ = s.EnsureDefaults(ctx)
	_ = s.SetSetting(ctx, SettingSkipForwarded, "true")
	_ = s.UpsertGroup(ctx, WatchedGroup{Account: acctA, JID: "1@g.us", Name: "Shared", Enabled: true})
	_ = s.UpsertGroup(ctx, WatchedGroup{Account: acctB, JID: "1@g.us", Name: "Shared", Enabled: false})
	_ = s.SetIncludeForwardedFor(ctx, acctB, "1@g.us", true)

	if !s.GroupEnabledFor(ctx, acctA, "1@g.us") || s.GroupEnabledFor(ctx, acctB, "1@g.us") {
		t.Error("ticks must be per account")
	}
	if !s.GroupEnabled(ctx, "1@g.us") {
		t.Error("ticked by one account counts as ticked for the download queues")
	}
	if s.IncludeForwardedFor(ctx, acctA, "1@g.us") || !s.IncludeForwardedFor(ctx, acctB, "1@g.us") {
		t.Error("forwarded flag must be per account")
	}
	if s.IncludeForwardedFor(ctx, "", "1@g.us") {
		t.Error("any-account view: only A has it ticked, and A skips forwarded")
	}
	if s.GroupEnabledFor(ctx, acctA, "9@g.us") || s.IncludeForwardedFor(ctx, acctA, "9@g.us") {
		t.Error("unknown group: unticked, default forwarded")
	}
	gs, _ := s.Groups(ctx)
	if len(gs) != 2 {
		t.Fatalf("want one row per account: %+v", gs)
	}
	// upsert keeps the account's own forwarded flag
	_ = s.UpsertGroup(ctx, WatchedGroup{Account: acctB, JID: "1@g.us", Enabled: true})
	if !s.IncludeForwardedFor(ctx, acctB, "1@g.us") || !s.GroupEnabledFor(ctx, acctB, "1@g.us") {
		t.Error("upsert changed the forwarded flag")
	}
	// queues and sender lists must not duplicate a group seen by two accounts
	if _, err := s.AddPending(ctx, PendingMedia{GroupJID: "1@g.us", MsgID: "p1", TakenAt: time.Now(), Media: []byte{1}, Account: acctA}); err != nil {
		t.Fatal(err)
	}
	if pg, _ := s.PendingEnabledGroups(ctx); len(pg) != 1 {
		t.Errorf("pending groups %v", pg)
	}
	if rows, _ := s.PendingForGroup(ctx, "1@g.us"); len(rows) != 1 || rows[0].Account != acctA {
		t.Errorf("pending account not kept: %+v", rows)
	}
	_ = s.RecordSkipped(ctx, Skipped{ChatJID: "1@g.us", MsgID: "s1", MediaType: MediaImage, Reason: SkipExpired, Account: acctB})
	_ = s.RecordSkipped(ctx, Skipped{ChatJID: "1@g.us", MsgID: "s1", MediaType: MediaImage, Reason: SkipExpired, Account: acctA})
	if ks, _ := s.ListSkipped(ctx, SkippedFilter{Account: acctB}); len(ks) != 1 || ks[0].Account != acctB {
		t.Errorf("skipped account: first recorder wins: %+v", ks)
	}
	if ks, _ := s.ListSkipped(ctx, SkippedFilter{Account: acctA}); len(ks) != 0 {
		t.Errorf("skipped account filter: %+v", ks)
	}
	if _, err := s.SendersSeen(ctx, true); err != nil {
		t.Error(err)
	}
}

func TestAccountsTableAndWarnings(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	isNew, err := s.SaveAccountDevice(ctx, acctA, "61400000001:14@s.whatsapp.net", "61400000001", "Alex", "Account 1")
	if err != nil || !isNew {
		t.Fatalf("new %v %v", isNew, err)
	}
	_ = s.SetAccountLabel(ctx, acctA, "Home")
	if isNew, _ := s.SaveAccountDevice(ctx, acctA, "61400000001:15@s.whatsapp.net", "61400000001", "", "Account 9"); isNew {
		t.Error("re-pair of the same phone is not a new account")
	}
	a, ok, _ := s.AccountByJID(ctx, acctA)
	if !ok || a.Label != "Home" || a.DeviceJID != "61400000001:15@s.whatsapp.net" || !a.Enabled {
		t.Fatalf("re-pair: %+v", a)
	}
	now := time.Now()
	if a.Warning(now) != "" {
		t.Errorf("fresh account warns: %q", a.Warning(now))
	}
	_ = s.SetAccountStatus(ctx, acctA, AccountConnected, "")
	a, _, _ = s.AccountByJID(ctx, acctA)
	if a.Status != AccountConnected || a.LastConnectedAt.IsZero() {
		t.Errorf("connected: %+v", a)
	}
	_ = s.SetAccountStatus(ctx, acctA, AccountDisconnected, "connection lost")
	a, _, _ = s.AccountByJID(ctx, acctA)
	if w := a.Warning(a.LastConnectedAt.Add(9 * 24 * time.Hour)); w != "" {
		t.Errorf("9 days: %q", w)
	}
	if w := a.Warning(a.LastConnectedAt.Add(11 * 24 * time.Hour)); w == "" {
		t.Error("11 days without connecting should warn")
	}
	_ = s.MarkAccountLoggedOut(ctx, acctA, "logged out")
	a, _, _ = s.AccountByJID(ctx, acctA)
	if a.Status != AccountLoggedOut || a.DeviceJID != "" || a.Warning(now) == "" || a.Name() != "Home" {
		t.Errorf("logged out: %+v", a)
	}
	if err := s.SetAccountLabel(ctx, "nobody@s.whatsapp.net", "x"); err == nil {
		t.Error("renaming an unknown account should fail")
	}
	_ = s.DeleteAccount(ctx, acctA)
	if accs, _ := s.Accounts(ctx); len(accs) != 0 {
		t.Error("delete")
	}
}
