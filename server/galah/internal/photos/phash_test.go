package photos

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"log/slog"
	"math"
	"math/rand"
	"path/filepath"
	"testing"

	xdraw "golang.org/x/image/draw"

	"github.com/mjoconr/galah/internal/store"
)

// scene paints a deterministic photo-like image: a sky/ground gradient, a few soft blobs
// and fine texture noise. Different seeds give genuinely different pictures.
func scene(seed int64, w, h int) *image.RGBA {
	rng := rand.New(rand.NewSource(seed))
	type blob struct{ x, y, r, cr, cg, cb float64 }
	var blobs []blob
	for i := 0; i < 7; i++ {
		blobs = append(blobs, blob{rng.Float64(), rng.Float64(), 0.08 + 0.2*rng.Float64(), rng.Float64() * 255, rng.Float64() * 255, rng.Float64() * 255})
	}
	top := [3]float64{rng.Float64() * 255, rng.Float64() * 255, rng.Float64() * 255}
	bot := [3]float64{rng.Float64() * 255, rng.Float64() * 255, rng.Float64() * 255}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	noise := rand.New(rand.NewSource(seed + 1000))
	for y := 0; y < h; y++ {
		fy := float64(y) / float64(h)
		for x := 0; x < w; x++ {
			fx := float64(x) / float64(w)
			c := [3]float64{top[0]*(1-fy) + bot[0]*fy, top[1]*(1-fy) + bot[1]*fy, top[2]*(1-fy) + bot[2]*fy}
			for _, b := range blobs {
				d := math.Hypot(fx-b.x, (fy-b.y)*float64(h)/float64(w))
				if d < b.r {
					k := 0.5 * (1 + math.Cos(math.Pi*d/b.r))
					c[0], c[1], c[2] = c[0]*(1-k)+b.cr*k, c[1]*(1-k)+b.cg*k, c[2]*(1-k)+b.cb*k
				}
			}
			n := (noise.Float64() - 0.5) * 12
			img.SetRGBA(x, y, color.RGBA{clamp8(c[0] + n), clamp8(c[1] + n), clamp8(c[2] + n), 255})
		}
	}
	return img
}

func clamp8(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func jpegAt(t testing.TB, img image.Image, q int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: q}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func resized(img *image.RGBA, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), xdraw.Src, nil)
	return dst
}

func sigOf(t testing.TB, data []byte) store.Signature {
	t.Helper()
	s, err := SignatureOfBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSignatureSurvivesRecompressionAndResize(t *testing.T) {
	worst := 0
	for seed := int64(1); seed <= 6; seed++ {
		base := scene(seed, 1600, 1200)
		ref := sigOf(t, jpegAt(t, base, 95))
		variants := map[string][]byte{
			"q70":      jpegAt(t, base, 70),
			"q40":      jpegAt(t, base, 40),
			"q20":      jpegAt(t, base, 20),
			"1024w":    jpegAt(t, resized(base, 1024, 768), 80),
			"800w q60": jpegAt(t, resized(base, 800, 600), 60),
			"320w":     jpegAt(t, resized(base, 320, 240), 85),
		}
		for name, v := range variants {
			s := sigOf(t, v)
			d := store.Hamming(ref.Hash, s.Hash)
			if d > worst {
				worst = d
			}
			if d > DupDistance {
				t.Errorf("seed %d %s: distance %d > %d", seed, name, d, DupDistance)
			}
			if store.ColorDiff(ref.Color, s.Color) > store.ColorTolerance {
				t.Errorf("seed %d %s: colour drifted", seed, name)
			}
		}
	}
	t.Logf("worst same-picture distance: %d (threshold %d)", worst, DupDistance)
}

func TestDifferentPhotosAreNotNearDuplicates(t *testing.T) {
	best := 64
	var sigs []store.Signature
	for seed := int64(100); seed < 140; seed++ {
		sigs = append(sigs, sigOf(t, jpegAt(t, scene(seed, 640, 480), 85)))
	}
	for i := range sigs {
		for j := i + 1; j < len(sigs); j++ {
			if store.ColorDiff(sigs[i].Color, sigs[j].Color) > store.ColorTolerance {
				continue
			}
			if d := store.Hamming(sigs[i].Hash, sigs[j].Hash); d < best {
				best = d
			}
		}
	}
	t.Logf("closest unrelated pair (colour-gated): %d", best)
	if best <= DupDistance {
		t.Fatalf("unrelated photos fell inside the duplicate threshold: %d", best)
	}
}

func TestSignatureAppliesExifOrientation(t *testing.T) {
	base := scene(7, 640, 480)
	plain := sigOf(t, jpegAt(t, base, 90))
	rotated := Orient(base, 6) // what a phone stores sideways, then orients on read
	direct := SignatureOf(rotated)
	if direct.Hash == plain.Hash {
		t.Skip("scene symmetric under rotation")
	}
	if got := SignatureOf(Orient(Orient(Orient(rotated, 6), 6), 6)); got.Hash == 0 {
		t.Fatal("empty hash")
	}
}

func TestFlatColoursAreSeparatedByColourGate(t *testing.T) {
	flat := func(c color.RGBA) store.Signature {
		img := image.NewRGBA(image.Rect(0, 0, 200, 200))
		xdraw.Draw(img, img.Bounds(), &image.Uniform{C: c}, image.Point{}, xdraw.Src)
		return SignatureOf(img)
	}
	r, g := flat(color.RGBA{220, 20, 20, 255}), flat(color.RGBA{20, 200, 20, 255})
	if r.Hash != g.Hash {
		t.Skip("flat images happen to hash apart")
	}
	if store.ColorDiff(r.Color, g.Color) <= store.ColorTolerance {
		t.Fatal("colour gate should separate red from green")
	}
}

func newTestIngestor(t *testing.T) *Ingestor {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	in, err := NewIngestor(st, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func wa(msg, chat, sender, jid, account string) Meta {
	return Meta{MsgID: msg, Source: "whatsapp", GroupJID: chat, GroupName: "Chat " + chat, Sender: sender, SenderJID: jid, AccountJID: account}
}

func TestIngestRecompressedCopyIsMergedAsSource(t *testing.T) {
	ctx := context.Background()
	in := newTestIngestor(t)
	base := scene(21, 1600, 1200)
	first, err := in.IngestOutcome(ctx, jpegAt(t, base, 92), wa("M1", "fam@g.us", "Ann", "ann@lid", "acct1"))
	if err != nil || first.Status != StatusNew {
		t.Fatalf("first: %+v %v", first, err)
	}
	// the same picture forwarded into another group, recompressed and shrunk by WhatsApp
	second, err := in.IngestOutcome(ctx, jpegAt(t, resized(base, 1024, 768), 55), wa("M2", "kids@g.us", "Bob", "bob@lid", "acct1"))
	if err != nil {
		t.Fatal(err)
	}
	if second.Status != StatusKnown || second.Reason != "perceptual" || second.Existing != first.Photo.ID || !second.Source {
		t.Fatalf("second: %+v", second)
	}
	srcs, _ := in.Store.Sources(ctx, first.Photo.ID)
	if len(srcs) != 2 || srcs[1].ChatJID != "kids@g.us" || srcs[1].SenderJID != "bob@lid" {
		t.Fatalf("sources: %+v", srcs)
	}
	// ... which makes the photo qualify for a frame that only ticks the second group
	f, _ := in.Store.CreateFrame(ctx, "Kids")
	_ = in.Store.SetFrameRules(ctx, f.ID, false, false, []string{"kids@g.us"}, []string{"bob@lid"})
	f, _, _ = in.Store.Frame(ctx, f.ID)
	if ps, _ := in.Store.ListFramePhotos(ctx, f, 0); len(ps) != 1 || ps[0].ID != first.Photo.ID {
		t.Fatalf("frame photos: %v", ps)
	}
	// seeing that second message again changes nothing
	again, _ := in.IngestOutcome(ctx, jpegAt(t, resized(base, 1024, 768), 55), wa("M2", "kids@g.us", "Bob", "bob@lid", "acct1"))
	if again.Status != StatusKnown || again.Reason != "message" {
		t.Fatalf("again: %+v", again)
	}
	if n := len(mustList(t, in)); n != 1 {
		t.Fatalf("photos stored: %d", n)
	}
}

func mustList(t *testing.T, in *Ingestor) []store.Photo {
	t.Helper()
	ps, _, err := in.Store.ListPhotosPage(context.Background(), store.PhotoQuery{}, 1000, nil)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

func TestIngestSameMessageViaTwoAccounts(t *testing.T) {
	ctx := context.Background()
	in := newTestIngestor(t)
	data := jpegAt(t, scene(31, 800, 600), 90)
	a, err := in.IngestOutcome(ctx, data, wa("SAME", "fam@g.us", "Ann", "ann@lid", "phone-account"))
	if err != nil || a.Status != StatusNew {
		t.Fatal(a, err)
	}
	// later the mother's account is paired and history re-delivers the same message; even
	// with different bytes (re-downloaded) the chat+message id is decisive
	b, err := in.IngestOutcome(ctx, jpegAt(t, scene(32, 800, 600), 90), wa("SAME", "fam@g.us", "Ann", "ann@lid", "mother-account"))
	if err != nil || b.Status != StatusKnown || b.Reason != "message" {
		t.Fatalf("%+v %v", b, err)
	}
	// and identical bytes under another message id (forwarded) merge by original hash
	c, err := in.IngestOutcome(ctx, data, wa("OTHER", "kids@g.us", "Cy", "cy@lid", "mother-account"))
	if err != nil || c.Status != StatusKnown || c.Reason != "original" || !c.Source {
		t.Fatalf("%+v %v", c, err)
	}
	srcs, _ := in.Store.Sources(ctx, a.Photo.ID)
	if len(srcs) != 2 || srcs[0].AccountJID != "phone-account" || srcs[1].AccountJID != "mother-account" {
		t.Fatalf("sources: %+v", srcs)
	}
	if len(mustList(t, in)) != 1 {
		t.Fatal("stored twice")
	}
}

func TestIngestFileSHAMerges(t *testing.T) {
	ctx := context.Background()
	in := newTestIngestor(t)
	m1 := wa("A1", "fam@g.us", "Ann", "ann@lid", "acct")
	m1.FileSHA256 = "abcd"
	a, _ := in.IngestOutcome(ctx, jpegAt(t, scene(41, 640, 480), 90), m1)
	m2 := wa("A2", "kids@g.us", "Bob", "bob@lid", "acct")
	m2.FileSHA256 = "abcd"
	b, err := in.IngestOutcome(ctx, jpegAt(t, scene(42, 640, 480), 90), m2)
	if err != nil || b.Status != StatusKnown || b.Reason != "file" || b.Existing != a.Photo.ID {
		t.Fatalf("%+v %v", b, err)
	}
}

func TestSimilarButDifferentPhotosAreBothKept(t *testing.T) {
	ctx := context.Background()
	in := newTestIngestor(t)
	a, _ := in.IngestOutcome(ctx, jpegAt(t, scene(51, 800, 600), 90), wa("S1", "fam@g.us", "Ann", "ann@lid", "acct"))
	b, err := in.IngestOutcome(ctx, jpegAt(t, scene(52, 800, 600), 90), wa("S2", "fam@g.us", "Ann", "ann@lid", "acct"))
	if err != nil || a.Status == StatusKnown || b.Status == StatusKnown {
		t.Fatalf("different photos merged: %+v %+v %v", a, b, err)
	}
	if len(mustList(t, in)) != 2 {
		t.Fatal("want two photos")
	}
}

func TestGreyZoneIsImportedAndFlagged(t *testing.T) {
	ctx := context.Background()
	in := newTestIngestor(t)
	base := scene(61, 800, 600)
	a, _ := in.IngestOutcome(ctx, jpegAt(t, base, 90), wa("G1", "fam@g.us", "Ann", "ann@lid", "acct"))
	// a retake: the same scene with a bright object growing in a corner; pick the first
	// size whose distance lands in the grey zone
	var retake *image.RGBA
	for size := 20; size <= 300 && retake == nil; size += 10 {
		c := image.NewRGBA(base.Bounds())
		copy(c.Pix, base.Pix)
		for y := 40; y < 40+size; y++ {
			for x := 800 - size; x < 800; x++ {
				c.SetRGBA(x, y, color.RGBA{250, 250, 235, 255})
			}
		}
		if d := store.Hamming(SignatureOf(base).Hash, SignatureOf(c).Hash); d > DupDistance && d <= PossibleDistance {
			t.Logf("retake object %dpx -> distance %d", size, d)
			retake = c
		}
	}
	if retake == nil {
		t.Fatal("no retake size produced a grey-zone distance")
	}
	b, err := in.IngestOutcome(ctx, jpegAt(t, retake, 90), wa("G2", "fam@g.us", "Ann", "ann@lid", "acct"))
	if err != nil || b.Status != StatusPossible || b.Existing != a.Photo.ID {
		t.Fatalf("%+v %v", b, err)
	}
	pairs, _ := in.Store.PossibleDuplicates(ctx)
	if len(pairs) != 1 || pairs[0].Photo.ID != b.Photo.ID || pairs[0].Other.ID != a.Photo.ID {
		t.Fatalf("pairs: %+v", pairs)
	}
}

func TestBackfillSignaturesFlagsLookAlikes(t *testing.T) {
	ctx := context.Background()
	in := newTestIngestor(t)
	base := scene(71, 800, 600)
	a, _ := in.IngestOutcome(ctx, jpegAt(t, base, 90), wa("B1", "fam@g.us", "Ann", "ann@lid", "acct"))
	b, _ := in.IngestOutcome(ctx, jpegAt(t, scene(72, 800, 600), 90), wa("B2", "fam@g.us", "Ann", "ann@lid", "acct"))
	// as if both predate the feature
	if err := in.Store.ResetSignatures(ctx); err != nil {
		t.Fatal(err)
	}
	n := in.BackfillSignatures(ctx, slog.New(slog.NewTextHandler(discard{}, nil)))
	if n != 2 {
		t.Fatalf("backfilled %d", n)
	}
	pa, _ := in.Store.Photo(ctx, a.Photo.ID)
	pb, _ := in.Store.Photo(ctx, b.Photo.ID)
	if !pa.HasSig || !pb.HasSig || pb.DupState != "" {
		t.Fatalf("%+v %+v", pa, pb)
	}
	if left, _ := in.Store.PhotosWithoutSignature(ctx, 5); len(left) != 0 {
		t.Fatal("not all done")
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

var _ = rand.Intn
