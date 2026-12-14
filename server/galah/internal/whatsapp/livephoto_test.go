package whatsapp

import (
	"context"
	"testing"

	"github.com/mjoconr/galah/internal/store"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// motionChild wraps a video the way WhatsApp sends the motion part of a live photo.
func motionChild(parentID, path string, assoc waE2E.MessageAssociation_AssociationType) *waE2E.Message {
	return &waE2E.Message{
		MessageContextInfo: &waE2E.MessageContextInfo{MessageAssociation: &waE2E.MessageAssociation{
			AssociationType: assoc.Enum(), ParentMessageKey: &waCommon.MessageKey{ID: proto.String(parentID)},
		}},
		AssociatedChildMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			DirectPath: proto.String(path), FileSHA256: []byte(path), MediaKey: []byte("mk"), FileLength: proto.Uint64(4096),
			Mimetype: proto.String("video/mp4"), Seconds: proto.Uint32(3),
			ContextInfo: &waE2E.ContextInfo{PairedMediaType: waE2E.ContextInfo_MOTION_PHOTO_CHILD.Enum()},
		}}},
	}
}

func motionEvent(id, parent, path string) *events.Message {
	return imgEvent(id, nil, func(e *events.Message) {
		e.Message = motionChild(parent, path, waE2E.MessageAssociation_MOTION_PHOTO)
		e.RawMessage = e.Message
	})
}

func TestLivePhotoMotionIsArchivedAndLinked(t *testing.T) {
	s, st, ing, dl, files := vidSetup(t)
	ctx := context.Background()
	files["/v/motion"] = []byte("motion-bytes")
	dl.fn = func(string) ([]byte, error) { return []byte("jpegbytes"), nil }

	// the still is an ordinary image and is stored as a normal photo
	if out, err := s.handleMessage(ctx, dl, imgEvent("STILL1", nil, nil)); err != nil || out != OutIngested {
		t.Fatalf("still: %q %v", out, err)
	}
	out, err := s.handleMessage(ctx, dl, motionEvent("MOTION1", "STILL1", "/v/motion"))
	if err != nil || out != OutVideoQueued {
		t.Fatalf("motion: %q %v", out, err)
	}
	row, err := st.VideoByMessage(ctx, groupJID.String(), "MOTION1")
	if err != nil || !row.LivePhoto || row.ParentMsgID != "STILL1" || row.Status != store.VideoPending {
		t.Fatalf("row %+v %v", row, err)
	}
	if res := s.RunVideos(ctx); res.Archived != 1 {
		t.Fatalf("%+v", res)
	}
	row, _ = st.VideoByMessage(ctx, groupJID.String(), "MOTION1")
	if row.Status != store.VideoArchived || !row.LivePhoto || row.ParentMsgID != "STILL1" {
		t.Errorf("archived %+v", row)
	}
	if len(ing.metas) != 1 {
		t.Errorf("only the still is a photo, got %d", len(ing.metas))
	}
	lc, _ := st.LivePhotoCountsByChat(ctx)
	if lc[groupJID.String()].Saved != 1 {
		t.Errorf("counts %+v", lc)
	}

	// an HD dual-upload copy uses the same wrapper but is not a live photo: still ignored
	hd := imgEvent("HD1", nil, func(e *events.Message) {
		e.Message = motionChild("STILL1", "/v/hd", waE2E.MessageAssociation_HD_VIDEO_DUAL_UPLOAD)
		e.Message.AssociatedChildMessage.Message.VideoMessage.ContextInfo = nil
		e.RawMessage = e.Message
	})
	if out, _ := s.handleMessage(ctx, dl, hd); out != OutNoImage {
		t.Errorf("HD copy: %q", out)
	}
	if st.HasVideo(ctx, groupJID.String(), "HD1") {
		t.Error("HD copy must not be archived")
	}
}

func TestLivePhotoMotionFilteredIsLoggedAsLivePhoto(t *testing.T) {
	s, st, _, dl, _ := vidSetup(t)
	ctx := context.Background()
	ev := motionEvent("MOTIONV", "STILLV", "/v/mv")
	ev.IsViewOnce = true
	if out, _ := s.handleMessage(ctx, dl, ev); out != OutViewOnce {
		t.Fatalf("%q", out)
	}
	k := skippedAll(t, st)["MOTIONV"]
	if !k.LivePhoto || k.Reason != store.SkipViewOnce || len(k.Media) != 0 {
		t.Errorf("%+v", k)
	}

	// expired motion part: logged as a live photo, with its download fields kept
	files := map[string][]byte{}
	_ = files
	if out, _ := s.handleMessage(ctx, dl, motionEvent("MOTIONX", "STILLX", "/v/mx")); out != OutVideoQueued {
		t.Fatal(out)
	}
	s.dl = &stubDL{fn: func(string) ([]byte, error) { return nil, whatsmeow.ErrMediaDownloadFailedWith410 }}
	s.RunVideos(ctx)
	k = skippedAll(t, st)["MOTIONX"]
	if !k.LivePhoto || k.Reason != store.SkipExpired || len(k.Media) == 0 || k.MediaType != store.MediaVideo {
		t.Errorf("expired motion: %+v", k)
	}
}

func TestHistoryLivePhotoMotion(t *testing.T) {
	s, st, _, _, files := vidSetup(t)
	ctx := context.Background()
	files["/v/hm"] = []byte("history-motion")
	h := history(waHistorySync.HistorySync_INITIAL_BOOTSTRAP,
		conv(groupJID.String(),
			webMsg(groupJID.String(), "HSTILL", base, "Alex", imgMsg(nil)),
			webMsg(groupJID.String(), "HMOTION", base, "Alex", motionChild("HSTILL", "/v/hm", waE2E.MessageAssociation_MOTION_PHOTO)),
		),
	)
	stats := s.CaptureHistory(ctx, parse, h)
	if stats.VideoStored != 1 || stats.Stored != 1 {
		t.Fatalf("%+v", stats)
	}
	row, err := st.VideoByMessage(ctx, groupJID.String(), "HMOTION")
	if err != nil || !row.LivePhoto || row.ParentMsgID != "HSTILL" {
		t.Fatalf("%+v %v", row, err)
	}
	if res := s.RunVideos(ctx); res.Archived != 1 {
		t.Errorf("%+v", res)
	}
}
