package whatsapp

import (
	"context"
	"testing"
	"time"

	"github.com/mjoconr/galah/internal/store"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func fwdImg(im *waE2E.ImageMessage) {
	im.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true)}
	im.DirectPath = proto.String("/v/t62/fwd")
	im.MediaKey = []byte("mediakey")
}

// The forwarded flag is per group: one group can keep forwards while another skips them.
func TestForwardedIsPerGroup(t *testing.T) {
	s, st, ing, dl := setup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: groupJID.String(), Name: "Post2Galah", Enabled: true})
	other := imgEvent("X", fwdImg, nil)
	otherChat := other.Info.Chat
	otherChat.User = "1203630000000002"
	other.Info.Chat = otherChat
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: otherChat.String(), Name: "Family", Enabled: true})

	if out, _ := s.handleMessage(ctx, dl, imgEvent("F1", fwdImg, nil)); out != OutForwarded {
		t.Fatalf("default skips forwarded: %q", out)
	}
	_ = st.SetIncludeForwarded(ctx, groupJID.String(), true)
	if out, err := s.handleMessage(ctx, dl, imgEvent("F2", fwdImg, nil)); err != nil || out != OutIngested {
		t.Fatalf("group with include forwarded: %q %v", out, err)
	}
	if out, _ := s.handleMessage(ctx, dl, other); out != OutForwarded {
		t.Errorf("other group must keep its own setting: %q", out)
	}
	if len(ing.metas) != 1 {
		t.Errorf("ingested %d", len(ing.metas))
	}
}

func TestForwardedVideoIsPerGroup(t *testing.T) {
	s, st, _, _, _ := vidSetup(t)
	ctx := context.Background()
	e := vidEventSkip("VFWD", nil)
	if _, why := s.filterVideo(ctx, e); why != OutForwarded {
		t.Fatalf("default: %q", why)
	}
	_ = st.SetIncludeForwarded(ctx, groupJID.String(), true)
	if v, why := s.filterVideo(ctx, e); v == nil {
		t.Errorf("include on: %q", why)
	}
}

// Switching "include forwarded" on re-queues forwarded photos skipped earlier (with keys),
// and the backfill then downloads them.
func TestRecoverForwardedAfterSwitchOn(t *testing.T) {
	s, st, _, dl := bfSetup(t)
	ctx := context.Background()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: groupJID.String(), Name: "Post2Galah", Enabled: true})
	for _, id := range []string{"A", "B"} {
		if out, _ := s.handleMessage(ctx, dl, imgEvent(id, fwdImg, nil)); out != OutForwarded {
			t.Fatalf("%s: %q", id, out)
		}
	}
	got := skippedAll(t, st)
	for _, id := range []string{"A", "B"} {
		if k := got[id]; k.Reason != store.SkipForwarded || len(k.Media) == 0 {
			t.Fatalf("forwarded image %s must be logged with download keys: %+v", id, k)
		}
	}
	_ = st.SetIncludeForwarded(ctx, groupJID.String(), true)
	if i, v := s.RecoverForwarded(ctx, groupJID.String()); i != 2 || v != 0 {
		t.Fatalf("requeue: %d %d", i, v)
	}
	time.Sleep(200 * time.Millisecond) // let the background kick finish
	if i, v := s.RecoverForwarded(ctx, groupJID.String()); i != 0 || v != 0 {
		t.Errorf("second call must not queue again: %d %d", i, v)
	}
	s.RunBackfill(ctx) // the background kick may already have done it
	if ids := pendingIDs(t, st, groupJID.String()); len(ids) != 0 {
		t.Errorf("still pending after backfill: %v", ids)
	}
	if len(dl.calls) != 2 {
		t.Errorf("downloads = %d, want 2", len(dl.calls))
	}
	got = skippedAll(t, st)
	for _, id := range []string{"A", "B"} {
		if got[id].State != store.SkippedRecovered {
			t.Errorf("%s state %q", id, got[id].State)
		}
	}
}
