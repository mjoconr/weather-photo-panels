package photos

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mjoconr/galah/internal/store"
)

// Meta describes where a photo came from.
type Meta struct {
	MsgID     string
	Source    string // "whatsapp" or "upload"
	Sender    string
	Caption   string
	GroupJID  string
	GroupName string
	TakenAt   time.Time

	// Source details (group/chat today; direct chats later). GroupJID/GroupName hold the
	// source chat's JID and name whatever its type.
	SenderJID  string // sender's JID (may be a LID), "" when unknown
	ChatType   string // group | direct | upload; derived from GroupJID/Source when empty
	AccountJID string // linked WhatsApp account that received the message
	FileSHA256 string // WhatsApp's media hash (hex), when known

	Forwarded bool // WhatsApp marked the message as forwarded
}

// Status says what Ingest did with a photo.
type Status int

const (
	StatusNew      Status = iota // stored as a new photo
	StatusPossible               // stored, but looks like an existing photo: flagged for review
	StatusKnown                  // already held (same message, file or picture); nothing stored
)

// Outcome is the detailed result of IngestOutcome.
type Outcome struct {
	Status   Status
	Photo    *store.Photo // the new photo (StatusNew/StatusPossible)
	Existing string       // id of the photo already held (StatusKnown, StatusPossible)
	Distance int          // Hamming distance to Existing, when a perceptual match decided it
	Reason   string       // message | file | original | perceptual
	Source   bool         // an extra source was recorded on Existing
}

func (m Meta) source(photoID string) store.Source {
	ct := m.ChatType
	if ct == "" {
		ct = store.ChatTypeFor(m.Source, m.GroupJID)
	}
	return store.Source{PhotoID: photoID, ChatJID: m.GroupJID, ChatType: ct, ChatName: m.GroupName, SenderJID: m.SenderJID,
		SenderName: strings.TrimSpace(m.Sender), MsgID: m.MsgID, AccountJID: m.AccountJID, FileSHA256: m.FileSHA256, TakenAt: m.TakenAt}
}

// Ingestor renders photos, writes files under Dir and records them in the store.
//
//	Dir/originals/<id>.<ext>  raw bytes as received
//	Dir/rendered/<id>.jpg     800x1280 baseline JPEG
//	Dir/thumbs/<id>.jpg       240x384 thumbnail
type Ingestor struct {
	Store *store.Store
	Dir   string
	Loc   *time.Location // galah's timezone, for EXIF dates without an offset (nil = time.Local)
}

// NewIngestor creates the sub-directories and returns an Ingestor.
func NewIngestor(st *store.Store, dir string) (*Ingestor, error) {
	for _, d := range []string{"originals", "rendered", "thumbs"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o750); err != nil {
			return nil, err
		}
	}
	return &Ingestor{Store: st, Dir: dir}, nil
}

// RenderedPath returns the path of a rendered JPEG.
func (in *Ingestor) RenderedPath(id string) string {
	return filepath.Join(in.Dir, "rendered", id+".jpg")
}

// ThumbPath returns the path of a thumbnail.
func (in *Ingestor) ThumbPath(id string) string { return filepath.Join(in.Dir, "thumbs", id+".jpg") }

// ErrDuplicate is returned when the photo was already ingested.
var ErrDuplicate = store.ErrDuplicate

// Ingest processes one photo. It returns store.ErrDuplicate (and a nil photo) when the
// picture is already held; see IngestOutcome for the details.
func (in *Ingestor) Ingest(ctx context.Context, data []byte, m Meta) (*store.Photo, error) {
	o, err := in.IngestOutcome(ctx, data, m)
	if err != nil {
		return nil, err
	}
	if o.Status == StatusKnown {
		return nil, store.ErrDuplicate
	}
	return o.Photo, nil
}

// known records m as one more source of an existing photo (never for uploads).
func (in *Ingestor) known(ctx context.Context, existing, reason string, dist int, m Meta) (Outcome, error) {
	added, err := in.Store.AddSource(ctx, existing, m.source(existing))
	if err != nil {
		return Outcome{}, err
	}
	return Outcome{Status: StatusKnown, Existing: existing, Reason: reason, Distance: dist, Source: added}, nil
}

// KnownFile records m as another source of the photo whose WhatsApp file hash is
// m.FileSHA256, if one exists, and reports whether it did. Callers use it to skip a
// download that would only produce a duplicate.
func (in *Ingestor) KnownFile(ctx context.Context, m Meta) bool {
	if m.FileSHA256 == "" {
		return false
	}
	id, ok := in.Store.PhotoByFileSHA(ctx, m.FileSHA256)
	if !ok {
		return false
	}
	_, err := in.known(ctx, id, "file", 0, m)
	return err == nil
}

// IngestOutcome processes one photo and reports what happened. In order:
//   - the same chat+message id (whichever linked account saw it)  -> known, nothing stored;
//   - WhatsApp's file hash, or the original bytes' SHA-256, seen   -> known, source added;
//   - the same picture by perceptual hash (re-encoded, resized)    -> known, source added;
//   - merely similar (grey zone)                                   -> stored, flagged;
//   - anything else                                                -> stored.
func (in *Ingestor) IngestOutcome(ctx context.Context, data []byte, m Meta) (Outcome, error) {
	sum := sha256.Sum256(data)
	origSHA := hex.EncodeToString(sum[:])
	if m.MsgID != "" {
		if id, ok := in.Store.PhotoByMessage(ctx, m.GroupJID, m.MsgID); ok {
			return Outcome{Status: StatusKnown, Existing: id, Reason: "message"}, nil
		}
	}
	if m.FileSHA256 != "" {
		if id, ok := in.Store.PhotoByFileSHA(ctx, m.FileSHA256); ok {
			return in.known(ctx, id, "file", 0, m)
		}
	}
	if id, ok := in.Store.PhotoByOrigSHA(ctx, origSHA); ok {
		return in.known(ctx, id, "original", 0, m)
	}
	r, err := Render(data)
	if err != nil {
		return Outcome{}, err
	}
	nearID, dist, near := in.Store.NearestSignature(ctx, r.Sig)
	if near && dist <= DupDistance {
		return in.known(ctx, nearID, "perceptual", dist, m)
	}
	if t, ok := exifTakenAt(data, in.Loc); ok {
		m.TakenAt = t
	}
	id := store.NewID()
	rsum := sha256.Sum256(r.JPEG)
	if m.Source == "" {
		m.Source = "upload"
	}
	p := store.Photo{
		ID: id, MsgID: m.MsgID, OrigSHA256: origSHA, SHA256: hex.EncodeToString(rsum[:]),
		Bytes: int64(len(r.JPEG)), Source: m.Source, Sender: strings.TrimSpace(m.Sender),
		Caption: strings.TrimSpace(m.Caption), GroupJID: m.GroupJID, GroupName: m.GroupName,
		OrigExt: r.Ext, TakenAt: m.TakenAt, CreatedAt: time.Now(),
		HasSig: true, Sig: r.Sig,
		SenderJID: m.SenderJID, ChatType: m.ChatType, AccountJID: m.AccountJID, FileSHA256: m.FileSHA256,
	}
	out := Outcome{Status: StatusNew, Photo: &p}
	if near && dist <= PossibleDistance {
		p.DupOf, p.DupDist, p.DupState = nearID, dist, "possible"
		out.Status, out.Existing, out.Distance, out.Reason = StatusPossible, nearID, dist, "perceptual"
	}
	if p.TakenAt.IsZero() {
		p.TakenAt = p.CreatedAt
	}
	files := []struct {
		path string
		data []byte
	}{
		{filepath.Join(in.Dir, "originals", id+"."+r.Ext), data},
		{in.RenderedPath(id), r.JPEG},
		{in.ThumbPath(id), r.Thumb},
	}
	var written []string
	cleanup := func() {
		for _, w := range written {
			os.Remove(w)
		}
	}
	for _, f := range files {
		if err := writeAtomic(f.path, f.data); err != nil {
			cleanup()
			return Outcome{}, fmt.Errorf("write %s: %w", f.path, err)
		}
		written = append(written, f.path)
	}
	if err := in.Store.InsertPhoto(ctx, p); err != nil {
		cleanup()
		if errors.Is(err, store.ErrDuplicate) { // lost a race with a concurrent ingest of the same thing
			return Outcome{Status: StatusKnown, Reason: "original"}, nil
		}
		return Outcome{}, err
	}
	if m.Forwarded {
		// Only newly stored photos: a duplicate never changes an existing photo's metadata.
		_ = in.Store.MarkPhotoForwarded(ctx, id)
	}
	return out, nil
}

func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
