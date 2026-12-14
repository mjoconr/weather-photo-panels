package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func states(t *testing.T, s *Store) map[string]string {
	t.Helper()
	list, err := s.ListSkipped(context.Background(), SkippedFilter{State: "all"})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, k := range list {
		out[k.MsgID] = k.State
	}
	return out
}

// Startup reconciliation resolves open records whose message was handled since, and is
// idempotent.
func TestReconcileSkippedResolvesHandledRecords(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "g.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.EnsureDefaults(ctx)
	g := "1@g.us"
	add := func(id, typ string, live bool) {
		if err := s.RecordSkipped(ctx, Skipped{ChatJID: g, MsgID: id, MediaType: typ, Reason: SkipForwarded, Media: []byte("k"), LivePhoto: live, TakenAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	add("VDUP", MediaVideo, false)  // video_archive duplicate (the Post2Galah case)
	add("LDUP", MediaVideo, true)   // live photo motion part, duplicate
	add("VARC", MediaVideo, false)  // video archived
	add("PHOTO", MediaImage, false) // photo stored for this message
	add("OPEN", MediaImage, false)  // nothing stored: stays open
	add("VPEND", MediaVideo, false) // video still pending: stays open

	vid := func(id, status string, live bool) {
		if _, err := s.AddVideo(ctx, Video{ChatJID: g, MsgID: id, Status: status, LivePhoto: live}); err != nil {
			t.Fatal(err)
		}
	}
	vid("VDUP", VideoDuplicate, false)
	vid("LDUP", VideoDuplicate, true)
	vid("VARC", VideoArchived, false)
	vid("VPEND", VideoPending, false)
	if err := s.InsertPhoto(ctx, Photo{ID: "aaaaaaaaaaaaaaaa", MsgID: "PHOTO", OrigSHA256: "o1", SHA256: "s1", Source: "whatsapp", GroupJID: g, ChatType: ChatGroup}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err = Open(path) // restart: reconciliation runs
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"VDUP": SkippedDuplicate, "LDUP": SkippedDuplicate, "VARC": SkippedRecovered, "PHOTO": SkippedRecovered, "OPEN": SkippedOpen, "VPEND": SkippedOpen}
	got := states(t, s)
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s: state %q want %q", id, got[id], w)
		}
	}
	counts, _ := s.SkippedCounts(ctx)
	if counts[g] != 2 {
		t.Errorf("open count %d, want 2", counts[g])
	}
	if dup, _ := s.ListSkipped(ctx, SkippedFilter{State: SkippedDuplicate}); len(dup) != 2 {
		t.Errorf("duplicate filter shows %d, want 2", len(dup))
	}
	rec, dup, err := s.ReconcileSkipped(ctx)
	if err != nil || rec != 0 || dup != 0 {
		t.Errorf("second run changed rows: %d %d %v", rec, dup, err)
	}
	s.Close()
}
