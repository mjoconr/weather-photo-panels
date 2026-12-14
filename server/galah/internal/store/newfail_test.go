package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func firstFailed(t *testing.T, s *Store, msg string) int64 {
	t.Helper()
	var v int64
	if err := s.db.QueryRow("SELECT first_failed_at FROM skipped_media WHERE msg_id = ?", msg).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// setTimes moves a record's timestamps into the past, as if it had been recorded then.
func setTimes(t *testing.T, s *Store, msg string, at time.Time) {
	t.Helper()
	if _, err := s.db.Exec("UPDATE skipped_media SET created_at = ?, updated_at = ?, first_failed_at = CASE WHEN first_failed_at > 0 THEN ? ELSE 0 END WHERE msg_id = ?",
		at.Unix(), at.Unix(), at.Unix(), msg); err != nil {
		t.Fatal(err)
	}
}

func TestFailedDownloadsCountsOnlyNewFailures(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	since := now.Add(-24 * time.Hour)
	old := now.Add(-20 * 24 * time.Hour)

	// old backlog: expired items first recorded weeks ago
	for _, id := range []string{"OLD1", "OLD2", "OLD3"} {
		if err := s.RecordSkipped(ctx, Skipped{ChatJID: "1@g.us", MsgID: id, MediaType: MediaImage, Reason: SkipExpired}); err != nil {
			t.Fatal(err)
		}
		setTimes(t, s, id, old)
	}
	if n := s.FailedDownloadsSince(ctx, since); n != 0 {
		t.Fatalf("old backlog counted: %d", n)
	}

	// touched again: history sync records them again, a retry fails again, reconciliation runs
	for _, id := range []string{"OLD1", "OLD2"} {
		_ = s.RecordSkipped(ctx, Skipped{ChatJID: "1@g.us", MsgID: id, MediaType: MediaImage, Reason: SkipExpired, SeenVia: "history"})
	}
	ks, _ := s.ListSkipped(ctx, SkippedFilter{Chat: "1@g.us"})
	for _, k := range ks {
		if k.MsgID == "OLD3" {
			_ = s.SkippedAttempt(ctx, k.ID, SkipExpired, "410")
		}
	}
	_, _, _ = s.ReconcileSkipped(ctx)
	if n := s.FailedDownloadsSince(ctx, since); n != 0 {
		t.Errorf("touched old backlog counted again: %d", n)
	}
	for _, id := range []string{"OLD1", "OLD2", "OLD3"} {
		if ff := firstFailed(t, s, id); ff != old.Unix() {
			t.Errorf("%s first_failed_at moved: %d want %d", id, ff, old.Unix())
		}
	}

	// a genuinely new failure counts
	_ = s.RecordSkipped(ctx, Skipped{ChatJID: "1@g.us", MsgID: "NEW1", MediaType: MediaImage, Reason: SkipDownload})
	if n := s.FailedDownloadsSince(ctx, since); n != 1 {
		t.Errorf("new failure: %d want 1", n)
	}
	// recorded again later: still one
	_ = s.RecordSkipped(ctx, Skipped{ChatJID: "1@g.us", MsgID: "NEW1", MediaType: MediaImage, Reason: SkipGaveUp})
	if n := s.FailedDownloadsSince(ctx, since); n != 1 {
		t.Errorf("re-recorded new failure: %d want 1", n)
	}
	// not a download failure: not counted
	_ = s.RecordSkipped(ctx, Skipped{ChatJID: "1@g.us", MsgID: "FWD1", MediaType: MediaImage, Reason: SkipForwarded})
	if n := s.FailedDownloadsSince(ctx, since); n != 1 {
		t.Errorf("forwarded counted: %d", n)
	}
	// ...until it first fails (requeued forwarded item whose download fails)
	_ = s.RecordSkipped(ctx, Skipped{ChatJID: "1@g.us", MsgID: "FWD1", MediaType: MediaImage, Reason: SkipExpired})
	if n := s.FailedDownloadsSince(ctx, since); n != 2 {
		t.Errorf("forwarded that later failed: %d want 2", n)
	}
}

func TestMigrateFirstFailedTwice(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "g.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.RecordSkipped(ctx, Skipped{ChatJID: "1@g.us", MsgID: "E1", MediaType: MediaImage, Reason: SkipExpired})
	_ = s.RecordSkipped(ctx, Skipped{ChatJID: "1@g.us", MsgID: "F1", MediaType: MediaImage, Reason: SkipForwarded})
	old := time.Now().Add(-10 * 24 * time.Hour).Unix()
	_, _ = s.db.Exec("UPDATE skipped_media SET created_at = ?, updated_at = ?", old, time.Now().Unix())
	s.Close()
	db, _ := sql.Open("sqlite", DSN(path))
	if _, err := db.Exec("ALTER TABLE skipped_media DROP COLUMN first_failed_at"); err != nil {
		t.Fatal(err)
	}
	db.Close()

	var first int64
	for run := 0; run < 3; run++ {
		s, err = Open(path)
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if ff := firstFailed(t, s, "E1"); ff != old {
			t.Errorf("run %d: backfill %d want created_at %d", run, ff, old)
		}
		if ff := firstFailed(t, s, "F1"); ff != 0 {
			t.Errorf("run %d: forwarded record got first_failed_at %d", run, ff)
		}
		if run == 1 {
			// a failure recorded after the migration keeps its own time across restarts
			_ = s.RecordSkipped(ctx, Skipped{ChatJID: "1@g.us", MsgID: "N1", MediaType: MediaImage, Reason: SkipGaveUp})
			first = firstFailed(t, s, "N1")
			if first == 0 {
				t.Error("new failure has no first_failed_at")
			}
		}
		if run == 2 && firstFailed(t, s, "N1") != first {
			t.Error("restart changed first_failed_at")
		}
		if n := s.FailedDownloadsSince(ctx, time.Now().Add(-24*time.Hour)); (run < 1 && n != 0) || (run >= 1 && n != 1) {
			t.Errorf("run %d: count %d", run, n)
		}
		s.Close()
	}
}
