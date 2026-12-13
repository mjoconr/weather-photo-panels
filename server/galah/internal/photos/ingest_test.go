package photos

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mjoconr/galah/internal/store"
)

func newIngestor(t *testing.T) (*Ingestor, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	in, err := NewIngestor(st, dir)
	if err != nil {
		t.Fatal(err)
	}
	return in, st
}

func TestIngestWritesFilesAndDedupes(t *testing.T) {
	in, st := newIngestor(t)
	ctx := context.Background()
	data := jpegBytes(t, splitImage(1200, 800, false))
	when := time.Date(2026, 12, 12, 10, 30, 0, 0, time.UTC)
	p, err := in.Ingest(ctx, data, Meta{MsgID: "ABC123", Source: "whatsapp", Sender: " Sarah ", Caption: "Beach day",
		GroupJID: "1@g.us", GroupName: "Family", TakenAt: when})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{
		filepath.Join(in.Dir, "originals", p.ID+".jpg"),
		filepath.Join(in.Dir, "rendered", p.ID+".jpg"),
		filepath.Join(in.Dir, "thumbs", p.ID+".jpg"),
	} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
	orig, _ := os.ReadFile(filepath.Join(in.Dir, "originals", p.ID+".jpg"))
	if string(orig) != string(data) {
		t.Error("original must be stored byte-for-byte")
	}
	got, err := st.Photo(ctx, p.ID)
	if err != nil || got.Sender != "Sarah" || got.Caption != "Beach day" || !got.TakenAt.Equal(when) || got.Bytes == 0 || len(got.SHA256) != 64 {
		t.Errorf("stored photo wrong: %+v %v", got, err)
	}
	// Same bytes again => duplicate (even with a different message id).
	if _, err := in.Ingest(ctx, data, Meta{MsgID: "OTHER", GroupJID: "1@g.us"}); !errors.Is(err, store.ErrDuplicate) {
		t.Errorf("same bytes: %v", err)
	}
	// Same message id, different bytes => duplicate.
	if _, err := in.Ingest(ctx, jpegBytes(t, splitImage(900, 600, false)), Meta{MsgID: "ABC123", GroupJID: "1@g.us"}); !errors.Is(err, store.ErrDuplicate) {
		t.Errorf("same msg id: %v", err)
	}
	// Garbage leaves nothing behind.
	if _, err := in.Ingest(ctx, []byte("nope"), Meta{}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("garbage: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(in.Dir, "rendered"))
	if len(entries) != 1 {
		t.Errorf("rendered dir has %d files, want 1", len(entries))
	}
}
