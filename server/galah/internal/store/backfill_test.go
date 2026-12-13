package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestPendingMediaLifecycle(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g := "120363@g.us"
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, p := range []PendingMedia{
		{GroupJID: g, MsgID: "B", TakenAt: t0.Add(time.Hour), Media: []byte("b"), SenderJID: "1@s.whatsapp.net", PushName: "Sarah", FromMe: true},
		{GroupJID: g, MsgID: "A", TakenAt: t0, Media: []byte("a")},
		{GroupJID: g, MsgID: "C", TakenAt: t0.Add(2 * time.Hour), Media: []byte("c")},
	} {
		if ok, err := s.AddPending(ctx, p); err != nil || !ok {
			t.Fatalf("add %s: %v %v", p.MsgID, ok, err)
		}
	}
	if ok, _ := s.AddPending(ctx, PendingMedia{GroupJID: g, MsgID: "A", TakenAt: t0}); ok {
		t.Error("same (group, msg) must not insert twice")
	}
	rows, _ := s.PendingForGroup(ctx, g)
	if len(rows) != 3 || rows[0].MsgID != "A" || rows[1].MsgID != "B" || rows[2].MsgID != "C" {
		t.Fatalf("order by original timestamp: %+v", rows)
	}
	if !rows[1].FromMe || rows[1].PushName != "Sarah" || string(rows[1].Media) != "b" || !rows[1].TakenAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("row round-trip: %+v", rows[1])
	}
	if got, _ := s.PendingEnabledGroups(ctx); len(got) != 0 {
		t.Errorf("unticked group listed: %v", got)
	}
	_ = s.UpsertGroup(ctx, WatchedGroup{JID: g, Enabled: true})
	if got, _ := s.PendingEnabledGroups(ctx); len(got) != 1 || got[0] != g {
		t.Errorf("ticked group missing: %v", got)
	}
	_ = s.FinishPending(ctx, g, "A", BackfillImported, "")
	_ = s.FinishPending(ctx, g, "B", BackfillUnavailable, "404")
	if n, _ := s.BumpPending(ctx, g, "C", "boom"); n != 1 {
		t.Errorf("bump = %d", n)
	}
	c, _ := s.BackfillCounts(ctx)
	if c[g] != (BackfillCounts{Pending: 1, Imported: 1, Unavailable: 1}) {
		t.Errorf("counts %+v", c[g])
	}
	rows, _ = s.PendingForGroup(ctx, g)
	if len(rows) != 1 || rows[0].MsgID != "C" || rows[0].Attempts != 1 {
		t.Errorf("remaining %+v", rows)
	}
}

func TestPurgePendingOnlyOldUntickedPending(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	old, fresh := now.Add(-31*24*time.Hour), now.Add(-29*24*time.Hour)
	_ = s.UpsertGroup(ctx, WatchedGroup{JID: "on@g.us", Enabled: true})
	_ = s.UpsertGroup(ctx, WatchedGroup{JID: "off@g.us", Enabled: false})
	add := func(g, id string, created time.Time) {
		if _, err := s.AddPending(ctx, PendingMedia{GroupJID: g, MsgID: id, TakenAt: now, CreatedAt: created}); err != nil {
			t.Fatal(err)
		}
	}
	add("off@g.us", "old", old)
	add("off@g.us", "fresh", fresh)
	add("on@g.us", "old", old)
	add("never-seen@g.us", "old", old) // group not even in watched_groups
	add("off@g.us", "oldDone", old)
	_ = s.FinishPending(ctx, "off@g.us", "oldDone", BackfillImported, "")
	n, err := s.PurgePending(ctx, now.Add(-30*24*time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("purged %d, %v (want 2: off/old and never-seen/old)", n, err)
	}
	c, _ := s.BackfillCounts(ctx)
	if c["off@g.us"] != (BackfillCounts{Pending: 1, Imported: 1}) || c["on@g.us"].Pending != 1 || c["never-seen@g.us"].Any() {
		t.Errorf("after purge: %+v", c)
	}
}
