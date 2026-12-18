package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/mjoconr/galah/internal/store"
)

// Admin controls for a feed's phone upload links (feed page, "Phone upload links").

// linkRow is one upload link as the feed page shows it.
type linkRow struct {
	ID, Label, DefaultSender string
	URL                      string
	Created, LastUsed        string
	Revoked                  bool
	RevokedAt                string
}

func (s *Server) linkRows(r *http.Request, feedID string) []linkRow {
	links, _ := s.Store.UploadLinks(r.Context(), feedID)
	base := strings.TrimSuffix(s.apiURL(r), "/api/v1/photos.json")
	var out []linkRow
	for _, l := range links {
		row := linkRow{ID: l.ID, Label: l.Label, DefaultSender: l.DefaultSender, URL: base + "/u/" + l.Token,
			Created: l.CreatedAt.In(s.loc).Format("2 Jan 2006"), Revoked: l.Revoked()}
		if !l.LastUsedAt.IsZero() {
			row.LastUsed = l.LastUsedAt.In(s.loc).Format("2 Jan 2006 3:04 PM")
		}
		if l.Revoked() {
			row.RevokedAt = l.RevokedAt.In(s.loc).Format("2 Jan 2006")
		}
		out = append(out, row)
	}
	return out
}

func (s *Server) linkFlash(w http.ResponseWriter, r *http.Request, feedID, msg string) {
	redirectTo(w, r, pathFeeds+"/"+feedID, msg, "upload-links")
}

func (s *Server) adminLinkCreate(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id := r.PathValue("id")
	_, err := s.Store.CreateUploadLink(r.Context(), id, r.PostForm.Get("label"), r.PostForm.Get("default_sender"))
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r)
	case err != nil:
		s.linkFlash(w, r, id, "Could not create the link: "+err.Error())
	default:
		s.linkFlash(w, r, id, "Phone upload link created. Copy it to the phone that will use it.")
	}
}

// linkAction runs one change on a link named by the path, scoped to the feed in the path.
func (s *Server) linkAction(w http.ResponseWriter, r *http.Request, fn func(feedID, linkID string) error, okMsg, missing string) {
	feedID, linkID := r.PathValue("id"), r.PathValue("link")
	if _, ok, err := s.Store.Feed(r.Context(), feedID); err != nil || !ok || !idRe.MatchString(linkID) {
		s.notFound(w, r)
		return
	}
	switch err := fn(feedID, linkID); {
	case errors.Is(err, store.ErrNotFound):
		s.linkFlash(w, r, feedID, missing)
	case err != nil:
		s.linkFlash(w, r, feedID, "Update failed: "+err.Error())
	default:
		s.linkFlash(w, r, feedID, okMsg)
	}
}

func (s *Server) adminLinkRotate(w http.ResponseWriter, r *http.Request) {
	s.linkAction(w, r, func(f, l string) error { _, err := s.Store.RotateUploadLink(r.Context(), f, l); return err },
		"New link made. The old address stopped working; copy the new one to the phone.", "That link is revoked or no longer exists.")
}

func (s *Server) adminLinkRevoke(w http.ResponseWriter, r *http.Request) {
	s.linkAction(w, r, func(f, l string) error { return s.Store.RevokeUploadLink(r.Context(), f, l) },
		"Link revoked. It no longer adds photos.", "That link was already revoked.")
}

func (s *Server) adminLinkDelete(w http.ResponseWriter, r *http.Request) {
	s.linkAction(w, r, func(f, l string) error { return s.Store.DeleteUploadLink(r.Context(), f, l) },
		"Revoked link deleted.", "Only revoked links can be deleted.")
}
