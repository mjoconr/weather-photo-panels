package whatsapp

import (
	"context"
	"image/color"
	"testing"

	"github.com/mjoconr/galah/internal/photos"
	"github.com/mjoconr/galah/internal/store"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func fwdVideo(vm *waE2E.VideoMessage) {
	vm.ContextInfo = &waE2E.ContextInfo{IsForwarded: proto.Bool(true)}
}

func stateOf(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	return skippedAll(t, st)[id].State
}

// The Post2Galah case: a forwarded video skipped earlier is re-queued when "include
// forwarded" is switched on, the video worker finds the same file already archived, and
// its not-downloaded record must be resolved as a duplicate.
func TestRequeuedForwardedVideoThatIsDuplicateIsResolved(t *testing.T) {
	s, st, _, _, files := vidSetup(t)
	ctx := context.Background()
	g := groupJID.String()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: g, Name: "Post2Galah", Enabled: true})
	files["/v/orig"] = []byte("clip-original")

	if out, _ := s.handleMessage(ctx, s.dl, vidEvent("ORIG", "/v/orig", nil, nil)); out != OutVideoQueued {
		t.Fatal(out)
	}
	if res := s.RunVideos(ctx); res.Archived != 1 {
		t.Fatalf("archive original: %+v", res)
	}
	// the same file, forwarded, arrives while forwarded videos are skipped
	if out, _ := s.handleMessage(ctx, s.dl, vidEvent("FWDV", "/v/orig", fwdVideo, nil)); out != OutForwarded {
		t.Fatalf("forwarded: %q", out)
	}
	if got := stateOf(t, st, "FWDV"); got != store.SkippedOpen {
		t.Fatalf("skipped state %q", got)
	}
	_ = st.SetIncludeForwarded(ctx, g, true)
	if _, v := s.RecoverForwarded(ctx, g); v != 1 {
		t.Fatalf("re-queued %d videos", v)
	}
	res := s.RunVideos(ctx)
	row, _ := st.VideoByMessage(ctx, g, "FWDV")
	if row.Status != store.VideoDuplicate {
		t.Fatalf("video row %+v (%+v)", row, res)
	}
	if got := stateOf(t, st, "FWDV"); got != store.SkippedDuplicate {
		t.Errorf("not-downloaded record state %q, want %q", got, store.SkippedDuplicate)
	}
	if n := mustCounts(t, st)[g]; n != 0 {
		t.Errorf("still counted as not downloaded: %d", n)
	}
}

func mustCounts(t *testing.T, st *store.Store) map[string]int {
	t.Helper()
	c, err := st.SkippedCounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// "Retry download of selected" on a video whose file is already archived resolves it as a
// duplicate without downloading again; one already marked duplicate is resolved too.
func TestManualRetryOfDuplicateVideoResolves(t *testing.T) {
	s, st, _, _, files := vidSetup(t)
	ctx := context.Background()
	g := groupJID.String()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: g, Name: "G", Enabled: true})
	files["/v/orig"] = []byte("clip-original")
	_, _ = s.handleMessage(ctx, s.dl, vidEvent("ORIG", "/v/orig", nil, nil))
	s.RunVideos(ctx)
	_, _ = s.handleMessage(ctx, s.dl, vidEvent("FWDV", "/v/orig", fwdVideo, nil))
	k := skippedAll(t, st)["FWDV"]
	before := len(s.dl.(*stubDL).calls)
	if r := s.RetrySkipped(ctx, []string{k.ID}); r.Recovered != 1 {
		t.Fatalf("retry: %+v", r)
	}
	if got := stateOf(t, st, "FWDV"); got != store.SkippedDuplicate {
		t.Errorf("state %q", got)
	}
	if len(s.dl.(*stubDL).calls) != before {
		t.Errorf("a duplicate must not be downloaded again")
	}
}

// A re-queued forwarded photo that matches a photo already held (exact duplicate) is
// resolved as a duplicate by the backfill.
func TestRequeuedForwardedPhotoDuplicateIsResolved(t *testing.T) {
	s, st, _, dl := bfSetup(t)
	ctx := context.Background()
	in, err := photos.NewIngestor(st, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.ing = in
	g := groupJID.String()
	_ = st.UpsertGroup(ctx, store.WatchedGroup{JID: g, Name: "G", Enabled: true})
	dl.fn = func(p string) ([]byte, error) { return tinyJPEG(t, color.RGBA{200, 0, 0, 255}), nil }
	if out, err := s.handleMessage(ctx, dl, imgEvent("ORIG", nil, nil)); err != nil || out != OutIngested {
		t.Fatalf("original: %q %v", out, err)
	}
	if out, _ := s.handleMessage(ctx, dl, imgEvent("FWDP", fwdImg, nil)); out != OutForwarded {
		t.Fatalf("forwarded: %q", out)
	}
	_ = st.SetIncludeForwarded(ctx, g, true)
	if i, _ := s.RecoverForwarded(ctx, g); i != 1 {
		t.Fatalf("re-queued %d photos", i)
	}
	s.RunBackfill(ctx)
	if got := stateOf(t, st, "FWDP"); got != store.SkippedDuplicate {
		t.Errorf("state %q, want duplicate", got)
	}
}
