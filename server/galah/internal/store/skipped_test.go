package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestSkippedRecords(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	k := Skipped{ChatJID: "g1@g.us", MsgID: "m1", SenderName: "Alex", MediaType: MediaImage, Reason: SkipDownload, Attempts: 1, LastError: "reset", Media: []byte("keys"), SeenVia: "live"}
	if err := s.RecordSkipped(ctx, k); err != nil {
		t.Fatal(err)
	}
	// a later record without keys keeps the stored keys, and attempts only grow
	if err := s.RecordSkipped(ctx, Skipped{ChatJID: "g1@g.us", MsgID: "m1", MediaType: MediaImage, Reason: SkipExpired}); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListSkipped(ctx, SkippedFilter{})
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	if got := list[0]; got.Reason != SkipExpired || string(got.Media) != "keys" || got.Attempts != 1 || got.SenderName != "Alex" || !got.Retryable() {
		t.Errorf("%+v", got)
	}
	// view-once never keeps keys
	_ = s.RecordSkipped(ctx, Skipped{ChatJID: "g1@g.us", MsgID: "vo", MediaType: MediaImage, Reason: SkipViewOnce, Media: []byte("secret")})
	vo, _ := s.ListSkipped(ctx, SkippedFilter{Reason: SkipViewOnce})
	if len(vo) != 1 || len(vo[0].Media) != 0 || vo[0].Retryable() {
		t.Errorf("view once: %+v", vo)
	}
	if err := s.MarkSkippedRecovered(ctx, "g1@g.us", "m1"); err != nil {
		t.Fatal(err)
	}
	if open, _ := s.ListSkipped(ctx, SkippedFilter{}); len(open) != 1 { // only the view-once record is still open
		t.Errorf("open %d", len(open))
	}
	if all, _ := s.ListSkipped(ctx, SkippedFilter{State: "all"}); len(all) != 2 {
		t.Errorf("all %d", len(all))
	}
	if c, _ := s.SkippedCounts(ctx); c["g1@g.us"] != 1 {
		t.Errorf("counts %v", c)
	}
	// recording again does not reopen a recovered record
	_ = s.RecordSkipped(ctx, k)
	if c, _ := s.SkippedCounts(ctx); c["g1@g.us"] != 1 {
		t.Errorf("reopened: %v", c)
	}
}

func TestSkippedMigrationCopiesOldUnavailableRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "galah.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"u1", "u2", "ok1"} {
		if _, err := s.AddPending(ctx, PendingMedia{GroupJID: "g@g.us", MsgID: id, PushName: "Alex", TakenAt: time.Unix(1000, 0), Media: []byte("k")}); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.FinishPending(ctx, "g@g.us", "u1", BackfillUnavailable, "download failed with status code 410")
	_ = s.FinishPending(ctx, "g@g.us", "u2", BackfillUnavailable, "gave up after 5 attempts: timeout")
	_ = s.FinishPending(ctx, "g@g.us", "ok1", BackfillImported, "")
	if _, err := s.AddVideo(ctx, Video{ChatJID: "g@g.us", MsgID: "v1", Status: VideoUnavailable, LastError: "media expired: 404"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddVideo(ctx, Video{ChatJID: "g@g.us", MsgID: "v2", Status: VideoOversize, LastError: "too big"}); err != nil {
		t.Fatal(err)
	}
	// pretend this is an older database that has no skipped records yet
	if _, err := s.db.Exec("DELETE FROM skipped_media"); err != nil {
		t.Fatal(err)
	}
	s.Close()

	for i := 0; i < 2; i++ { // reopening twice must not duplicate
		s, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		list, err := s.ListSkipped(ctx, SkippedFilter{})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]Skipped{}
		for _, k := range list {
			got[k.MsgID] = k
		}
		if len(got) != 4 {
			t.Fatalf("round %d: %d records: %v", i, len(got), got)
		}
		if got["u1"].Reason != SkipExpired || got["u2"].Reason != SkipGaveUp || got["v1"].Reason != SkipExpired || got["v2"].Reason != SkipOversize {
			t.Errorf("reasons: %s %s %s %s", got["u1"].Reason, got["u2"].Reason, got["v1"].Reason, got["v2"].Reason)
		}
		if got["v1"].MediaType != MediaVideo || got["u1"].MediaType != MediaImage || got["u1"].SenderName != "Alex" {
			t.Errorf("types: %+v", got)
		}
		if len(got["u1"].Media) != 0 {
			t.Error("finished rows had their keys dropped by older versions, so none can be copied")
		}
		s.Close()
	}
}

func TestChatPhotoStats(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	ins := func(id, chat, msg string, taken int64, hidden bool) {
		p := Photo{ID: id, MsgID: msg, OrigSHA256: "o" + id, SHA256: "s" + id, Source: "whatsapp", GroupJID: chat, ChatType: ChatGroup, TakenAt: time.Unix(taken, 0), Hidden: hidden}
		if err := s.InsertPhoto(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	ins("aaaaaaaaaaaaaaaa", "g1@g.us", "m1", 100, false)
	ins("bbbbbbbbbbbbbbbb", "g1@g.us", "m2", 300, true)
	ins("cccccccccccccccc", "g2@g.us", "m3", 200, false)
	// the same picture posted again in g1 is an extra source of an existing photo
	if _, err := s.AddSource(ctx, "aaaaaaaaaaaaaaaa", Source{ChatJID: "g1@g.us", ChatType: ChatGroup, MsgID: "m9", TakenAt: time.Unix(150, 0)}); err != nil {
		t.Fatal(err)
	}
	st, err := s.ChatPhotoStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	g1 := st["g1@g.us"]
	if g1.Photos != 2 || g1.Hidden != 1 || g1.Duplicates != 1 || g1.LastPhoto.Unix() != 300 {
		t.Errorf("g1 %+v", g1)
	}
	if g2 := st["g2@g.us"]; g2.Photos != 1 || g2.Hidden != 0 || g2.Duplicates != 0 {
		t.Errorf("g2 %+v", g2)
	}
	if _, ok := st["none@g.us"]; ok {
		t.Error("unknown chat")
	}
}
