package photos

import (
	"context"
	"github.com/mjoconr/galah/internal/store"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// BackfillSignatures fingerprints photos stored before perceptual hashing existed, oldest
// first, one at a time (so it never hogs the CPU or blocks serving), and flags any that
// look like an earlier photo as possible duplicates for the admin to review. Nothing is
// merged or hidden automatically. Photos whose original file is missing or undecodable are
// skipped for this run. It returns the number fingerprinted; ctx cancels it.
func (in *Ingestor) BackfillSignatures(ctx context.Context, log *slog.Logger) int {
	done := 0
	failed := map[string]bool{}
	for ctx.Err() == nil {
		batch, err := in.Store.PhotosWithoutSignature(ctx, 50+len(failed))
		if err != nil {
			log.Warn("signature backfill: list", "err", err)
			return done
		}
		progressed := false
		for _, p := range batch {
			if ctx.Err() != nil {
				return done
			}
			if failed[p.ID] {
				continue
			}
			sig, err := in.signatureOfStored(p.ID, p.OrigExt)
			if err != nil {
				log.Warn("signature backfill: skip", "photo", p.ID, "err", err)
				failed[p.ID] = true
				continue
			}
			if p.DupState == "" {
				if other, dist, ok := in.Store.NearestSignature(ctx, sig); ok && dist <= PossibleDistance && other != p.ID {
					_ = in.Store.FlagPossibleDup(ctx, p.ID, other, dist)
				}
			}
			if err := in.Store.SetSignature(ctx, p.ID, sig); err != nil {
				log.Warn("signature backfill: store", "photo", p.ID, "err", err)
				failed[p.ID] = true
				continue
			}
			done++
			progressed = true
			select { // yield: this is housekeeping
			case <-ctx.Done():
			case <-time.After(5 * time.Millisecond):
			}
		}
		if !progressed {
			break
		}
	}
	if done > 0 {
		log.Info("signature backfill complete", "photos", done, "skipped", len(failed))
	}
	return done
}

func (in *Ingestor) signatureOfStored(id, ext string) (store.Signature, error) {
	data, err := os.ReadFile(filepath.Join(in.Dir, "originals", id+"."+ext))
	if err != nil {
		return store.Signature{}, err
	}
	return SignatureOfBytes(data)
}
