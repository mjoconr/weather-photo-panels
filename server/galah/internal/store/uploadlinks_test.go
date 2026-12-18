package store

import (
	"context"
	"path/filepath"
	"testing"
)

func linkStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "galah.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.EnsureDefaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestUploadLinksLifecycle(t *testing.T) {
	s := linkStore(t)
	ctx := context.Background()
	f, _ := s.FirstFeed(ctx)
	other, _ := s.CreateFeed(ctx, "Other")

	l, err := s.CreateUploadLink(ctx, f.ID, "  Family   phone ", " Sam ")
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Token) != 32 || l.Label != "Family phone" || l.DefaultSender != "Sam" {
		t.Fatalf("link = %+v", l)
	}
	if _, err := s.CreateUploadLink(ctx, "0000000000000000", "", ""); err != ErrNotFound {
		t.Errorf("link for missing feed: %v", err)
	}
	got, ok := s.UploadLinkByToken(ctx, l.Token)
	if !ok || got.ID != l.ID || got.FeedID != f.ID {
		t.Fatalf("lookup: %+v %v", got, ok)
	}
	for _, bad := range []string{"", "nope", l.Token + "x"} {
		if _, ok := s.UploadLinkByToken(ctx, bad); ok {
			t.Errorf("token %q accepted", bad)
		}
	}

	// actions are scoped to the feed
	if err := s.RevokeUploadLink(ctx, other.ID, l.ID); err != ErrNotFound {
		t.Errorf("revoke through another feed: %v", err)
	}
	if _, err := s.RotateUploadLink(ctx, other.ID, l.ID); err != ErrNotFound {
		t.Errorf("rotate through another feed: %v", err)
	}

	if err := s.TouchUploadLink(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	links, _ := s.UploadLinks(ctx, f.ID)
	if len(links) != 1 || links[0].LastUsedAt.IsZero() || links[0].Token != l.Token {
		t.Fatalf("list = %+v", links)
	}

	// rotate: old token stops, new works, label kept
	nt, err := s.RotateUploadLink(ctx, f.ID, l.ID)
	if err != nil || nt == l.Token {
		t.Fatalf("rotate: %q %v", nt, err)
	}
	if _, ok := s.UploadLinkByToken(ctx, l.Token); ok {
		t.Error("old token still works after rotate")
	}
	if got, ok := s.UploadLinkByToken(ctx, nt); !ok || got.Label != "Family phone" {
		t.Errorf("new token: %+v %v", got, ok)
	}

	// active links cannot be deleted; revoked ones can
	if err := s.DeleteUploadLink(ctx, f.ID, l.ID); err != ErrNotFound {
		t.Errorf("delete active: %v", err)
	}
	if err := s.RevokeUploadLink(ctx, f.ID, l.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.UploadLinkByToken(ctx, nt); ok {
		t.Error("revoked token still works")
	}
	if _, err := s.RotateUploadLink(ctx, f.ID, l.ID); err != ErrNotFound {
		t.Errorf("rotate revoked: %v", err)
	}
	if err := s.DeleteUploadLink(ctx, f.ID, l.ID); err != nil {
		t.Errorf("delete revoked: %v", err)
	}
	if links, _ := s.UploadLinks(ctx, f.ID); len(links) != 0 {
		t.Errorf("after delete: %+v", links)
	}
}

func TestUploadLinksGoWithDeletedFeed(t *testing.T) {
	s := linkStore(t)
	ctx := context.Background()
	other, _ := s.CreateFeed(ctx, "Other")
	l, err := s.CreateUploadLink(ctx, other.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteFeed(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.UploadLinkByToken(ctx, l.Token); ok {
		t.Error("link of a deleted feed still works")
	}
}

func TestUploadLinksMigrationIdempotent(t *testing.T) {
	s := linkStore(t)
	ctx := context.Background()
	f, _ := s.FirstFeed(ctx)
	l, _ := s.CreateUploadLink(ctx, f.ID, "keep", "")
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.UploadLinkByToken(ctx, l.Token); !ok || got.Label != "keep" {
		t.Errorf("link lost on re-migrate: %+v %v", got, ok)
	}
}
