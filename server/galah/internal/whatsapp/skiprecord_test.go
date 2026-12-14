package whatsapp

import (
	"context"
	"errors"
	"testing"

	"github.com/mjoconr/galah/internal/store"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func skippedAll(t *testing.T, st *store.Store) map[string]store.Skipped {
	t.Helper()
	list, err := st.ListSkipped(context.Background(), store.SkippedFilter{State: "all"})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]store.Skipped{}
	for _, k := range list {
		out[k.MsgID] = k
	}
	return out
}

func TestLiveSkipsAreRecorded(t *testing.T) {
	s, st, _, dl := setup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: groupJID.String(), Name: "Group A", Enabled: true})
	fwd := func(im *waE2E.ImageMessage) { im.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true)} }
	eventsToSend := []*events.Message{
		imgEvent("ONCE", nil, func(e *events.Message) { e.IsViewOnce = true }),
		imgEvent("FWD", fwd, nil),
		imgEvent("HUGE", func(im *waE2E.ImageMessage) { im.FileLength = proto.Uint64(500 << 20) }, nil),
		imgEvent("STICK", nil, func(e *events.Message) {
			e.Message = &waE2E.Message{StickerMessage: &waE2E.StickerMessage{DirectPath: proto.String("/s/1"), MediaKey: []byte("mk")}}
		}),
		imgEvent("TEXT", nil, func(e *events.Message) { e.Message = &waE2E.Message{Conversation: proto.String("hi")} }),
		vidEventSkip("VONCE", func(e *events.Message) { e.IsViewOnce = true }),
		vidEventSkip("VFWD", nil),
	}
	for _, e := range eventsToSend {
		if _, err := s.handleMessage(ctx, dl, e); err != nil {
			t.Fatal(err)
		}
	}
	got := skippedAll(t, st)
	want := map[string][2]string{
		"ONCE":  {store.MediaImage, store.SkipViewOnce},
		"FWD":   {store.MediaImage, store.SkipForwarded},
		"HUGE":  {store.MediaImage, store.SkipOversize},
		"STICK": {store.MediaSticker, store.SkipSticker},
		"VONCE": {store.MediaVideo, store.SkipViewOnce},
	}
	for id, w := range want {
		k, ok := got[id]
		if !ok || k.MediaType != w[0] || k.Reason != w[1] || k.ChatJID != groupJID.String() || k.SenderName != "Sarah" || k.SeenVia != "live" {
			t.Errorf("%s: %+v (found %v)", id, k, ok)
		}
	}
	if _, ok := got["TEXT"]; ok {
		t.Error("text messages are not media and must not be recorded")
	}
	if k := got["ONCE"]; len(k.Media) != 0 || k.Retryable() {
		t.Errorf("view-once must keep metadata only: %+v", k)
	}
	if k := got["VONCE"]; len(k.Media) != 0 {
		t.Errorf("view-once video must keep metadata only: %+v", k)
	}
	for _, id := range []string{"FWD", "HUGE", "STICK"} {
		if k := got[id]; len(k.Media) == 0 {
			t.Errorf("%s should keep its download fields", id)
		}
	}
	if dl.calls != 0 {
		t.Errorf("recording must not download (%d)", dl.calls)
	}
	// the forwarded image keeps a usable slim proto
	im := &waE2E.ImageMessage{}
	if err := proto.Unmarshal(got["FWD"].Media, im); err != nil || im.GetDirectPath() == "" && im.GetMediaKey() == nil && im.GetURL() == "" {
		// imgEvent has no direct path by default; just ensure it decodes
		if err != nil {
			t.Errorf("slim proto: %v", err)
		}
	}
	_ = got["VFWD"]
}

func vidEventSkip(id string, tweak func(*events.Message)) *events.Message {
	return imgEvent(id, nil, func(e *events.Message) {
		vm := &waE2E.VideoMessage{DirectPath: proto.String("/v/" + id), MediaKey: []byte("mk"), FileLength: proto.Uint64(1000), Mimetype: proto.String("video/mp4")}
		if id == "VFWD" {
			vm.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true)}
		}
		e.Message = &waE2E.Message{VideoMessage: vm}
		if tweak != nil {
			tweak(e)
		}
	})
}

func TestLiveDownloadFailureIsRecordedAndRetryRecovers(t *testing.T) {
	s, st, ing, dl := setup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: groupJID.String(), Name: "Group A", Enabled: true})

	dl.err = errors.New("connection reset")
	if _, err := s.handleMessage(ctx, dl, imgEvent("FAIL1", nil, nil)); err == nil {
		t.Fatal("expected an error")
	}
	k := skippedAll(t, st)["FAIL1"]
	if k.Reason != store.SkipDownload || k.Attempts != 1 || k.LastError == "" || len(k.Media) == 0 || k.State != store.SkippedOpen {
		t.Fatalf("record: %+v", k)
	}

	// retry while the download still fails: counted, stays open
	s.dl = dl
	if res := s.RetrySkipped(ctx, []string{k.ID}); res.Failed != 1 || res.Recovered != 0 {
		t.Fatalf("retry: %+v", res)
	}
	if k = skippedAll(t, st)["FAIL1"]; k.Attempts != 2 || k.State != store.SkippedOpen {
		t.Fatalf("after failed retry: %+v", k)
	}

	// the media is back: retry stores it and marks the record recovered
	dl.err = nil
	if res := s.RetrySkipped(ctx, []string{k.ID}); res.Recovered != 1 || len(ing.metas) != 1 || ing.metas[0].MsgID != "FAIL1" {
		t.Fatalf("retry: %+v ingests %d", res, len(ing.metas))
	}
	if k = skippedAll(t, st)["FAIL1"]; k.State != store.SkippedRecovered || len(k.Media) != 0 {
		t.Fatalf("after recovery: %+v", k)
	}
	if open, _ := st.ListSkipped(ctx, store.SkippedFilter{}); len(open) != 0 {
		t.Errorf("recovered records should leave the open list: %d", len(open))
	}
}

func TestRetryRefusesViewOnceStickersAndUnticked(t *testing.T) {
	s, st, ing, dl := setup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: groupJID.String(), Name: "Group A", Enabled: true})
	_, _ = s.handleMessage(ctx, dl, imgEvent("ONCE", nil, func(e *events.Message) { e.IsViewOnce = true }))
	_, _ = s.handleMessage(ctx, dl, imgEvent("STICK", nil, func(e *events.Message) {
		e.Message = &waE2E.Message{StickerMessage: &waE2E.StickerMessage{DirectPath: proto.String("/s/1")}}
	}))
	all := skippedAll(t, st)
	s.dl = dl
	res := s.RetrySkipped(ctx, []string{all["ONCE"].ID, all["STICK"].ID})
	if res.Skipped != 2 || res.Recovered != 0 || dl.calls != 0 || len(ing.metas) != 0 {
		t.Fatalf("res %+v downloads %d", res, dl.calls)
	}
	// expired media stays recorded as expired after a retry
	dl.err = whatsmeow.ErrMediaDownloadFailedWith410
	_, _ = s.handleMessage(ctx, dl, imgEvent("GONE", nil, nil))
	g := skippedAll(t, st)["GONE"]
	if g.Reason != store.SkipExpired {
		t.Fatalf("expired live image: %+v", g)
	}
	if res := s.RetrySkipped(ctx, []string{g.ID}); res.Failed != 1 {
		t.Fatalf("%+v", res)
	}
	if g = skippedAll(t, st)["GONE"]; g.Reason != store.SkipExpired || g.Attempts != 2 {
		t.Errorf("after retry: %+v", g)
	}
	// unticked chat: not retried
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: groupJID.String(), Name: "Group A", Enabled: false})
	dl.err = nil
	before := dl.calls
	if res := s.RetrySkipped(ctx, []string{g.ID}); res.Skipped != 1 || dl.calls != before {
		t.Errorf("unticked: %+v", res)
	}
}

func TestHistorySkipsAreRecorded(t *testing.T) {
	s, st, _, _ := bfSetup(t)
	ctx := context.Background()
	h := history(waHistorySync.HistorySync_INITIAL_BOOTSTRAP,
		conv(oracle,
			webMsg(oracle, "HONCE", base, "Alex", imgMsg(func(im *waE2E.ImageMessage) { im.ViewOnce = proto.Bool(true) })),
			webMsg(oracle, "HFWD", base, "Alex", imgMsg(func(im *waE2E.ImageMessage) { im.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true)} })),
			webMsg(oracle, "HSTICK", base, "Alex", &waE2E.Message{StickerMessage: &waE2E.StickerMessage{DirectPath: proto.String("/s")}}),
			webMsg(oracle, "HTEXT", base, "Alex", &waE2E.Message{Conversation: proto.String("hi")}),
			webMsg(oracle, "HIMG", base, "Alex", imgMsg(nil)),
		),
	)
	s.CaptureHistory(ctx, parse, h)
	got := skippedAll(t, st)
	for id, reason := range map[string]string{"HONCE": store.SkipViewOnce, "HFWD": store.SkipForwarded, "HSTICK": store.SkipSticker} {
		if k, ok := got[id]; !ok || k.Reason != reason || k.SeenVia != "history" {
			t.Errorf("%s: %+v %v", id, k, ok)
		}
	}
	if _, ok := got["HTEXT"]; ok {
		t.Error("text recorded")
	}
	if _, ok := got["HIMG"]; ok {
		t.Error("a stored candidate is not 'not downloaded'")
	}
	if len(got["HONCE"].Media) != 0 || len(got["HFWD"].Media) == 0 {
		t.Error("keys: view-once none, forwarded kept")
	}
}
