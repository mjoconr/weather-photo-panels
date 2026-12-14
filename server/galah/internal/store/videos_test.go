package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestVideoArchiveStore(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.UpsertGroup(ctx, WatchedGroup{JID: "g1@g.us", Name: "G1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertGroup(ctx, WatchedGroup{JID: "g2@g.us", Name: "G2", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	mk := func(chat, msg, sha string, taken int64) Video {
		return Video{ChatJID: chat, MsgID: msg, FileSHA256: sha, TakenAt: time.Unix(taken, 0), Media: []byte("k"), Thumbnail: []byte("t"), Size: 10}
	}
	for _, v := range []Video{mk("g1@g.us", "m2", "AA", 200), mk("g1@g.us", "m1", "BB", 100), mk("g2@g.us", "m3", "CC", 50)} {
		if added, err := s.AddVideo(ctx, v); err != nil || !added {
			t.Fatalf("%v %v", added, err)
		}
	}
	if added, err := s.AddVideo(ctx, mk("g1@g.us", "m1", "ZZ", 1)); err != nil || added {
		t.Fatalf("duplicate chat+message must be ignored: %v %v", added, err)
	}
	if !s.HasVideo(ctx, "g1@g.us", "m1") || s.HasVideo(ctx, "g1@g.us", "nope") {
		t.Error("HasVideo")
	}
	due, err := s.DueVideos(ctx, time.Now(), 10)
	if err != nil || len(due) != 2 || due[0].MsgID != "m1" || due[1].MsgID != "m2" { // ticked chats only, oldest first
		t.Fatalf("due %v %v", due, err)
	}
	if due[0].FileSHA256 != "bb" {
		t.Errorf("hash is stored lower-case, got %q", due[0].FileSHA256)
	}
	n, err := s.RetryVideoLater(ctx, due[0].ID, "boom", time.Now().Add(time.Hour))
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if due, _ = s.DueVideos(ctx, time.Now(), 10); len(due) != 1 || due[0].MsgID != "m2" {
		t.Fatalf("backed-off row must not be due: %v", due)
	}
	if err := s.FinishVideo(ctx, due[0].ID, VideoArchived, "x.mp4", "xsha", 99, ""); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Video(ctx, due[0].ID)
	if got.Status != VideoArchived || got.Path != "x.mp4" || len(got.Media) != 0 || string(got.Thumbnail) != "t" {
		t.Fatalf("%+v", got)
	}
	if prev, ok := s.ArchivedVideoByFileSHA(ctx, "AA"); !ok || prev.Path != "x.mp4" {
		t.Errorf("lookup by file hash: %v %v", prev, ok)
	}
	if _, ok := s.ArchivedVideoByFileSHA(ctx, "BB"); ok {
		t.Error("a pending video is not an archived one")
	}
	if _, ok := s.ArchivedVideoByFileSHA(ctx, ""); ok {
		t.Error("empty hash")
	}
	c, _ := s.VideoCounts(ctx)
	if c.Pending != 2 || c.Archived != 1 || c.Bytes != 99 || !c.Any() {
		t.Errorf("%+v", c)
	}
	by, _ := s.VideoCountsByChat(ctx)
	if by["g1@g.us"].Archived != 1 || by["g1@g.us"].Pending != 1 || by["g2@g.us"].Pending != 1 {
		t.Errorf("%+v", by)
	}
	// unticked chats' parked rows are purged after the retention window; ticked ones never
	if n, _ := s.PurgeVideoRows(ctx, time.Now().Add(time.Hour)); n != 1 {
		t.Errorf("purged %d", n)
	}
	if c, _ = s.VideoCounts(ctx); c.Pending != 1 {
		t.Errorf("%+v", c)
	}
}

func TestVideoMigrationIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "galah.db")
	for i := 0; i < 2; i++ {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddVideo(context.Background(), Video{ChatJID: "g@g.us", MsgID: "m" + string(rune('a'+i))}); err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
}
