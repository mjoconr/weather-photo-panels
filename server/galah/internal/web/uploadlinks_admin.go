package web

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/mjoconr/galah/internal/store"
)

// Admin controls for a feed's phone upload links (feed page, "Phone upload links").

// linkRow is one upload link as the feed page shows it.
type linkRow struct {
	ID, Label, DefaultSender string
	SenderShown              string // default sender, or the label when none is set
	URL                      string
	Created, LastUsed        string
	Revoked                  bool
	RevokedAt                string
	Panels                   []panelChoice
	ShownOn                  string // panels that show this link's photos, for the summary line
}

// panelChoice is one active panel as a checkbox under a phone upload link.
type panelChoice struct {
	ID, Name, Board, Feed string
	Checked               bool // this link's photos are shown on the panel
	OwnFeed               bool // the panel shows the link's own feed, so it always shows them
}

type panelInfo struct {
	ID, Name, Board, FeedID, Feed string
}

// activePanels lists paired panels that still work, with the feed each one shows.
func (s *Server) activePanels(ctx context.Context) []panelInfo {
	toks, _ := s.Store.PanelTokens(ctx)
	feeds, _ := s.Store.Feeds(ctx)
	names := map[string]string{}
	for _, f := range feeds {
		names[f.ID] = f.Name
	}
	var out []panelInfo
	for _, t := range toks {
		if !t.Active() {
			continue
		}
		name := t.Label
		if name == "" {
			name = t.DeviceID
		}
		if name == "" {
			name = "Panel"
		}
		out = append(out, panelInfo{ID: t.ID, Name: name, Board: boardLabel(t.Board), FeedID: t.FeedID, Feed: names[t.FeedID]})
	}
	return out
}

func panelChoices(panels []panelInfo, feedID string, chosen map[string]bool) ([]panelChoice, string) {
	var out []panelChoice
	var shown []string
	for _, p := range panels {
		c := panelChoice{ID: p.ID, Name: p.Name, Board: p.Board, Feed: p.Feed, OwnFeed: p.FeedID == feedID}
		c.Checked = c.OwnFeed || chosen[p.ID]
		if c.Checked {
			shown = append(shown, p.Name)
		}
		out = append(out, c)
	}
	return out, strings.Join(shown, ", ")
}

func (s *Server) linkRows(r *http.Request, feedID string) []linkRow {
	links, _ := s.Store.UploadLinks(r.Context(), feedID)
	base := s.linkBase(r)
	panels := s.activePanels(r.Context())
	var out []linkRow
	for _, l := range links {
		row := linkRow{ID: l.ID, Label: l.Label, DefaultSender: l.DefaultSender, SenderShown: linkSender(l), URL: base + "/u/" + l.Token,
			Created: l.CreatedAt.In(s.loc).Format("2 Jan 2006"), Revoked: l.Revoked()}
		if !l.LastUsedAt.IsZero() {
			row.LastUsed = l.LastUsedAt.In(s.loc).Format("2 Jan 2006 3:04 PM")
		}
		if l.Revoked() {
			row.RevokedAt = l.RevokedAt.In(s.loc).Format("2 Jan 2006")
		} else {
			chosen := map[string]bool{}
			ids, _ := s.Store.LinkPanels(r.Context(), l.ID)
			for _, id := range ids {
				chosen[id] = true
			}
			row.Panels, row.ShownOn = panelChoices(panels, feedID, chosen)
		}
		out = append(out, row)
	}
	return out
}

func (s *Server) linkFlash(w http.ResponseWriter, r *http.Request, feedID, msg string) {
	redirectTo(w, r, pathFeeds+"/"+feedID, msg, "upload-links")
}

// shareLinkPhotos shows the feed's uploaded photos on the feeds of the given panels.
func (s *Server) shareLinkPhotos(ctx context.Context, feedID string, panelIDs []string) {
	if len(panelIDs) == 0 {
		return
	}
	want := map[string]bool{}
	for _, id := range panelIDs {
		want[id] = true
	}
	feedIDs := map[string]bool{}
	for _, p := range s.activePanels(ctx) {
		if want[p.ID] && p.FeedID != feedID {
			feedIDs[p.FeedID] = true
		}
	}
	if len(feedIDs) == 0 {
		return
	}
	f, ok, err := s.Store.Feed(ctx, feedID)
	if err != nil || !ok {
		return
	}
	photos, _ := s.Store.FeedUploadPhotoIDs(ctx, f)
	for _, pid := range photos {
		for fid := range feedIDs {
			_ = s.Store.SetFeedShown(ctx, fid, pid, true)
		}
	}
}

func (s *Server) adminLinkCreate(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id := r.PathValue("id")
	l, err := s.Store.CreateUploadLink(r.Context(), id, r.PostForm.Get("label"), r.PostForm.Get("default_sender"))
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r)
	case err != nil:
		s.linkFlash(w, r, id, "Could not create the link: "+err.Error())
	default:
		panels := r.PostForm["panel"]
		if r.PostForm.Get("panels_present") == "1" {
			_ = s.Store.SetLinkPanels(r.Context(), l.ID, panels)
			s.shareLinkPhotos(r.Context(), id, panels)
		}
		s.linkFlash(w, r, id, "Phone upload link created. Open it on the phone, or copy it there.")
	}
}

// adminLinkPanels saves which panels also show a link's photos, and shows the photos
// already added through this feed's uploads on those panels.
func (s *Server) adminLinkPanels(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	feedID, linkID := r.PathValue("id"), r.PathValue("link")
	if _, ok, err := s.Store.Feed(r.Context(), feedID); err != nil || !ok || !idRe.MatchString(linkID) {
		s.notFound(w, r)
		return
	}
	links, _ := s.Store.UploadLinks(r.Context(), feedID)
	found := false
	for _, l := range links {
		if l.ID == linkID && !l.Revoked() {
			found = true
		}
	}
	if !found {
		s.linkFlash(w, r, feedID, "That link is revoked or no longer exists.")
		return
	}
	panels := r.PostForm["panel"]
	if r.PostForm.Get("all") == "1" {
		panels = nil
		for _, p := range s.activePanels(r.Context()) {
			panels = append(panels, p.ID)
		}
	}
	if err := s.Store.SetLinkPanels(r.Context(), linkID, panels); err != nil {
		s.linkFlash(w, r, feedID, "Update failed: "+err.Error())
		return
	}
	s.shareLinkPhotos(r.Context(), feedID, panels)
	s.linkFlash(w, r, feedID, "Saved which panels show photos from this link.")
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
