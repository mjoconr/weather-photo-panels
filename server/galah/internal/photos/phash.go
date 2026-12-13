package photos

import (
	"image"
	"math"
	"sort"

	"github.com/mjoconr/galah/internal/store"
)

// Duplicate thresholds, in differing bits of the 64-bit hash (see store.Signature).
// Re-encoding, resizing and WhatsApp's own recompression of the same picture land at 0-3 in
// practice, so up to DupDistance a photo is the same picture and is not stored twice; its
// extra source is recorded against the photo already held. Between DupDistance and
// PossibleDistance the pictures merely look alike (a burst, a retake): both are kept, and
// the newer one is flagged for the admin Duplicates page to decide.
const (
	DupDistance      = 4
	PossibleDistance = 10
)

const (
	hashGrid = 32 // luma is averaged down to a 32x32 grid first (resolution independent)
	hashLow  = 8  // the lowest 8x8 DCT frequencies carry the hash
)

var dctCos = func() (t [hashLow][hashGrid]float64) {
	for u := 0; u < hashLow; u++ {
		for x := 0; x < hashGrid; x++ {
			t[u][x] = math.Cos(float64(2*x+1) * float64(u) * math.Pi / float64(2*hashGrid))
		}
	}
	return
}()

// SignatureOf fingerprints an already decoded, EXIF-oriented image: a perceptual hash (the
// low-frequency DCT of its 32x32 luma thumbnail, each coefficient above/below the median
// -> 64 bits), plus its mean colour. Averaging cells makes the hash independent of the
// resolution, and keeping only low frequencies makes it survive JPEG recompression,
// resizing and small edits. The mean colour separates flat images the hash cannot.
func SignatureOf(img *image.RGBA) store.Signature {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 1 || h < 1 {
		return store.Signature{}
	}
	var sum [hashGrid][hashGrid]float64
	var cnt [hashGrid][hashGrid]float64
	var tr, tg, tb, n uint64
	for y := 0; y < h; y++ {
		cy := y * hashGrid / h
		row := img.Pix[img.PixOffset(b.Min.X, b.Min.Y+y):]
		for x := 0; x < w; x++ {
			cx := x * hashGrid / w
			r, g, bl := uint64(row[x*4]), uint64(row[x*4+1]), uint64(row[x*4+2])
			sum[cy][cx] += 0.299*float64(r) + 0.587*float64(g) + 0.114*float64(bl)
			cnt[cy][cx]++
			tr, tg, tb, n = tr+r, tg+g, tb+bl, n+1
		}
	}
	var grid [hashGrid][hashGrid]float64
	for y := range grid {
		for x := range grid[y] {
			if cnt[y][x] > 0 {
				grid[y][x] = sum[y][x] / cnt[y][x]
			}
		}
	}
	// separable DCT-II, low frequencies only
	var rows [hashGrid][hashLow]float64
	for y := 0; y < hashGrid; y++ {
		for u := 0; u < hashLow; u++ {
			var a float64
			for x := 0; x < hashGrid; x++ {
				a += grid[y][x] * dctCos[u][x]
			}
			rows[y][u] = a
		}
	}
	var coef [hashLow * hashLow]float64
	for v := 0; v < hashLow; v++ {
		for u := 0; u < hashLow; u++ {
			var a float64
			for y := 0; y < hashGrid; y++ {
				a += rows[y][u] * dctCos[v][y]
			}
			coef[v*hashLow+u] = math.Round(a*100) / 100 // kill float noise so flat images hash to 0
		}
	}
	ac := append([]float64(nil), coef[1:]...) // exclude DC (overall brightness)
	sort.Float64s(ac)
	median := ac[len(ac)/2]
	var hash uint64
	for i := 1; i < len(coef); i++ {
		if coef[i] > median {
			hash |= 1 << uint(i)
		}
	}
	col := uint32(tr/n)<<16 | uint32(tg/n)<<8 | uint32(tb/n)
	return store.Signature{Hash: hash, Color: col}
}

// SignatureOfBytes decodes data the way Render does (EXIF orientation applied) and
// fingerprints it.
func SignatureOfBytes(data []byte) (store.Signature, error) {
	img, _, _, err := decodeOriented(data)
	if err != nil {
		return store.Signature{}, err
	}
	return SignatureOf(img), nil
}
