package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/mjoconr/galah/internal/store"
)

// Admin views for feeds and duplicates.
// formFeed reads the feed id from an admin form: "feed", or "frame" from a page
// opened before the rename.
func formFeed(f url.Values) string {
	if v := f.Get("feed"); v != "" {
		return v
	}
	return f.Get("frame")
}

// redirectOldFrames sends old /admin/frames... bookmarks to the same /admin/feeds... page.
func (s *Server) redirectOldFrames(w http.ResponseWriter, r *http.Request) {
	to := pathFeeds + strings.TrimPrefix(r.URL.Path, "/admin/frames")
	if r.URL.RawQuery != "" {
		to += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, to, http.StatusMovedPermanently)
}

const (
	pathFeeds      = "/admin/feeds"
	pathDuplicates = "/admin/duplicates"
)

// ---- the feed API (token -> feed) ----

// feedHandler is an API handler that already knows which feed the bearer token is.
type feedHandler func(w http.ResponseWriter, r *http.Request, f store.Feed)

// requireToken maps the bearer token to its feed: a paired panel's own token (see
// pairing.go), or a feed's shared token (every feed has its own; the first feed
// carries the pre-feeds device token, so old firmware keeps working).
func (s *Server) requireToken(next feedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		var f store.Feed
		if ok {
			f, ok = s.Store.FeedForToken(r.Context(), strings.TrimSpace(got))
		}
		if !ok {
			if n, _ := s.Store.Feeds(r.Context()); len(n) == 0 {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "not ready"})
				return
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="galah"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r, f)
	}
}

// ---- admin: feeds ----

type feedRow struct {
	ID      string
	Name    string
	Photos  int
	Summary string
	Weather int // weather-library photos on this feed
}

type pick struct {
	Value   string
	Label   string
	Detail  string
	Count   int
	Checked bool
}

type feedDetail struct {
	ID, Name, Token, Endpoint string
	AllGroups, Uploads        bool
	Chats                     []pick
	Senders                   []pick
	Photos                    int
	Weather                   int // weather-library photos on this feed
	CanDelete                 bool
	Links                     []linkRow
	Panels                    []panelChoice // active panels, all ticked, for a new phone upload link
	FeedPanels                string        // panels that show this feed itself
}

func ruleSummary(f store.Feed) string {
	var parts []string
	switch {
	case f.AllGroups:
		parts = append(parts, "All ticked groups")
	case len(f.Chats) == 1:
		parts = append(parts, "1 group")
	case len(f.Chats) > 1:
		parts = append(parts, fmt.Sprintf("%d groups", len(f.Chats)))
	default:
		parts = append(parts, "No groups")
	}
	if f.IncludeUploads {
		parts = append(parts, "uploads")
	}
	if len(f.Senders) == 0 {
		parts = append(parts, "everyone")
	} else if len(f.Senders) == 1 {
		parts = append(parts, "1 sender")
	} else {
		parts = append(parts, fmt.Sprintf("%d senders", len(f.Senders)))
	}
	return strings.Join(parts, " \u00b7 ")
}

func (s *Server) adminFeedsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := s.base(r, "feeds", "Feeds", "Each photo feed has its own token and its own choice of groups and people. Hiding a photo removes it from every feed.")
	feeds, _ := s.Store.Feeds(ctx)
	for _, f := range feeds {
		d.Feeds = append(d.Feeds, feedRow{ID: f.ID, Name: f.Name, Photos: s.Store.CountFeedPhotos(ctx, f), Summary: ruleSummary(f),
			Weather: s.Store.CountFrameWeatherPhotos(ctx, f)})
	}
	s.render(w, "feeds.html", "layout", d)
}

func (s *Server) adminFeedPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f, ok, err := s.Store.Feed(ctx, r.PathValue("id"))
	if err != nil || !ok {
		s.notFound(w, r)
		return
	}
	d := s.base(r, "feeds", f.Name, "Choose which photos this feed shows. A photo is shown when any of its sources (a group and sender it came from, or an upload) matches.")
	fd := &feedDetail{ID: f.ID, Name: f.Name, Token: f.Token, AllGroups: f.AllGroups, Uploads: f.IncludeUploads, Photos: s.Store.CountFeedPhotos(ctx, f), Weather: s.Store.CountFrameWeatherPhotos(ctx, f)}
	feeds, _ := s.Store.Feeds(ctx)
	fd.CanDelete = len(feeds) > 1
	fd.Endpoint = s.apiURL(r)

	// groups: every chat with photos, every ticked group, and whatever the feed already names
	names := map[string]string{}
	counts := map[string]int{}
	var order []string
	add := func(jid, name string) {
		if _, ok := names[jid]; !ok {
			order = append(order, jid)
		}
		if name != "" || names[jid] == "" {
			names[jid] = name
		}
	}
	groups, _ := s.Store.Groups(ctx)
	for _, g := range groups {
		if g.Enabled {
			add(g.JID, g.Name)
		}
	}
	chats, _ := s.Store.ChatsSeen(ctx)
	for _, c := range chats {
		add(c.JID, c.Name)
		counts[c.JID] = c.Photos
	}
	for _, c := range f.Chats {
		add(c, names[c])
	}
	sel := map[string]bool{}
	for _, c := range f.Chats {
		sel[c] = true
	}
	for _, jid := range order {
		label := names[jid]
		if label == "" {
			label = "(unnamed chat)"
		}
		fd.Chats = append(fd.Chats, pick{Value: jid, Label: label, Detail: jid, Count: counts[jid], Checked: sel[jid]})
	}
	sort.SliceStable(fd.Chats, func(i, j int) bool {
		if fd.Chats[i].Checked != fd.Chats[j].Checked {
			return fd.Chats[i].Checked
		}
		return fd.Chats[i].Count > fd.Chats[j].Count
	})

	// senders seen in ticked groups, plus any already chosen
	senders, _ := s.Store.SendersSeen(ctx, true)
	selS := map[string]bool{}
	for _, k := range f.Senders {
		selS[k] = true
	}
	seen := map[string]bool{}
	for _, x := range senders {
		seen[x.Key] = true
		label := x.Name
		if label == "" {
			label = x.Key
		}
		fd.Senders = append(fd.Senders, pick{Value: x.Key, Label: label, Detail: senderDetail(x), Count: x.Photos, Checked: selS[x.Key]})
	}
	for _, k := range f.Senders {
		if !seen[k] {
			fd.Senders = append(fd.Senders, pick{Value: k, Label: strings.TrimPrefix(k, "name:"), Detail: "not seen in ticked groups", Checked: true})
		}
	}
	fd.Links = s.linkRows(r, f.ID)
	fd.Panels, _ = panelChoices(s.activePanels(ctx), f.ID, nil)
	var own []string
	for i := range fd.Panels {
		fd.Panels[i].Checked = true // a new link starts shown on every panel
		if fd.Panels[i].OwnFeed {
			own = append(own, fd.Panels[i].Name)
		}
	}
	fd.FeedPanels = strings.Join(own, ", ")
	d.Feed = fd
	s.render(w, "feed.html", "layout", d)
}

func senderDetail(x store.SenderInfo) string {
	if x.JID != "" && x.Name != "" {
		return x.JID
	}
	return ""
}

func (s *Server) apiURL(r *http.Request) string {
	scheme := "https"
	if strings.HasPrefix(r.Host, "127.0.0.1") || strings.HasPrefix(r.Host, "localhost") || strings.HasPrefix(r.Host, "[::1]") {
		scheme = "http" // local development
	}
	return scheme + "://" + r.Host + "/api/v1/photos.json"
}

func (s *Server) feedFlash(w http.ResponseWriter, r *http.Request, id, msg string) {
	if id == "" {
		redirectTo(w, r, pathFeeds, msg, "")
		return
	}
	redirectTo(w, r, pathFeeds+"/"+id, msg, "")
}

func (s *Server) adminFeedCreate(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f, err := s.Store.CreateFeed(r.Context(), r.PostForm.Get("name"))
	if err != nil {
		s.feedFlash(w, r, "", "Could not add the feed: "+err.Error())
		return
	}
	s.feedFlash(w, r, f.ID, "Feed added. Choose which groups it shows, then give the feed its token.")
}

func (s *Server) adminFeedRename(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id := r.PathValue("id")
	switch err := s.Store.RenameFeed(r.Context(), id, r.PostForm.Get("name")); {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r)
	case err != nil:
		s.feedFlash(w, r, id, err.Error())
	default:
		s.feedFlash(w, r, id, "Renamed.")
	}
}

func (s *Server) adminFeedRules(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id := r.PathValue("id")
	f := r.PostForm
	err := s.Store.SetFeedRules(r.Context(), id, f.Get("all_groups") != "", f.Get("uploads") != "", f["chat"], f["sender"])
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r)
	case err != nil:
		s.feedFlash(w, r, id, "Saving failed: "+err.Error())
	default:
		s.feedFlash(w, r, id, "Saved. The feed picks the change up at its next refresh.")
	}
}

func (s *Server) adminFeedToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	switch _, err := s.Store.RegenerateFeedToken(r.Context(), id); {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r)
	case err != nil:
		s.feedFlash(w, r, id, "Could not regenerate the token: "+err.Error())
	default:
		s.feedFlash(w, r, id, "New token generated. Give it to this feed - the old one no longer works.")
	}
}

func (s *Server) adminFeedDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	switch err := s.Store.DeleteFeed(r.Context(), id); {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r)
	case errors.Is(err, store.ErrLastFeed):
		s.feedFlash(w, r, id, "The last feed cannot be deleted.")
	case err != nil:
		s.feedFlash(w, r, id, "Delete failed: "+err.Error())
	default:
		s.feedFlash(w, r, "", "Feed deleted.")
	}
}

// ---- admin: one photo's sources and feeds (feeds the large-photo dialog) ----

type infoSource struct {
	Chat    string `json:"chat"`
	Type    string `json:"type"`
	Sender  string `json:"sender"`
	Message string `json:"message"`
	Account string `json:"account"`
	When    string `json:"when"`
}

type infoFeed struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Shown    bool   `json:"shown"`
	ByRule   bool   `json:"by_rule"`
	Override string `json:"override"`
}

type photoInfo struct {
	OK       bool         `json:"ok"`
	ID       string       `json:"id"`
	Hidden   bool         `json:"hidden"`
	DupState string       `json:"dup_state"`
	Sources  []infoSource `json:"sources"`
	Feeds    []infoFeed   `json:"feeds"`
	Error    string       `json:"error,omitempty"`
}

func (s *Server) buildInfo(r *http.Request, id string) (photoInfo, int) {
	ctx := r.Context()
	if !idRe.MatchString(id) {
		return photoInfo{Error: "not found"}, http.StatusNotFound
	}
	p, err := s.Store.Photo(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return photoInfo{Error: "not found"}, http.StatusNotFound
		}
		return photoInfo{Error: "internal"}, http.StatusInternalServerError
	}
	info := photoInfo{OK: true, ID: id, Hidden: p.Hidden, DupState: p.DupState, Sources: []infoSource{}, Feeds: []infoFeed{}}
	srcs, _ := s.Store.Sources(ctx, id)
	for _, x := range srcs {
		chat := x.ChatName
		if chat == "" {
			chat = x.ChatJID
		}
		if x.ChatType == store.ChatUpload {
			chat = "Manual upload"
		}
		who := x.SenderName
		if who == "" {
			who = x.SenderJID
		}
		info.Sources = append(info.Sources, infoSource{Chat: chat, Type: x.ChatType, Sender: who, Message: x.MsgID, Account: x.AccountJID,
			When: x.TakenAt.In(s.loc).Format("2 Jan 2006 3:04 PM")})
	}
	states, _ := s.Store.FeedStates(ctx, id)
	for _, st := range states {
		info.Feeds = append(info.Feeds, infoFeed{ID: st.Feed.ID, Name: st.Feed.Name, Shown: st.Shown, ByRule: st.RuleMatch, Override: st.Override})
	}
	return info, http.StatusOK
}

func (s *Server) adminPhotoInfo(w http.ResponseWriter, r *http.Request) {
	info, code := s.buildInfo(r, r.PathValue("id"))
	writeJSON(w, code, info)
}

// adminPhotoFeeds shows or stops showing one photo on one feed (a per-photo override;
// no override is stored when the feed's rule already gives that answer).
func (s *Server) adminPhotoFeeds(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id := r.PathValue("id")
	feed, shown := formFeed(r.PostForm), r.PostForm.Get("shown") == "1"
	fail := func(code int, msg string) {
		if wantsJSON(r) {
			writeJSON(w, code, photoInfo{Error: msg})
			return
		}
		redirectTo(w, r, viewPath(r.PostForm.Get("view")), msg, "")
	}
	if !idRe.MatchString(id) {
		fail(http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Store.Photo(r.Context(), id); err != nil {
		fail(http.StatusNotFound, "not found")
		return
	}
	if err := s.Store.SetFeedShown(r.Context(), feed, id, shown); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(http.StatusNotFound, "no such feed")
			return
		}
		s.Logf("feed toggle: %v", err)
		fail(http.StatusInternalServerError, "Update failed")
		return
	}
	if wantsJSON(r) {
		info, code := s.buildInfo(r, id)
		writeJSON(w, code, info)
		return
	}
	redirectTo(w, r, viewPath(r.PostForm.Get("view")), "", "p-"+id)
}

// ---- admin: duplicates ----

type pairSide struct {
	ID, When, Sender, Group string
	Sources                 int
	Hidden                  bool
}

type pairRow struct {
	ID    string // the flagged photo's id (card id / anchor)
	Left  pairSide
	Right pairSide
	Dist  int
}

func (s *Server) adminDuplicatesPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := s.base(r, "duplicates", "Possible duplicates", "These look alike but are not byte-for-byte the same, so both were kept. Keep both, or merge: one is hidden and its sources move to the one you keep.")
	pairs, err := s.Store.PossibleDuplicates(ctx)
	if err != nil {
		s.Logf("duplicates: %v", err)
		http.Error(w, "database error", http.StatusInternalServerError)
		return
	}
	var ids []string
	for _, p := range pairs {
		ids = append(ids, p.Photo.ID, p.Other.ID)
	}
	counts, _ := s.Store.SourceCounts(ctx, ids)
	side := func(p store.Photo) pairSide {
		return pairSide{ID: p.ID, When: p.TakenAt.In(s.loc).Format("2 Jan 2006 3:04 PM"), Sender: p.Sender, Group: p.GroupName, Sources: counts[p.ID], Hidden: p.Hidden}
	}
	for _, p := range pairs {
		d.Pairs = append(d.Pairs, pairRow{ID: p.Photo.ID, Left: side(p.Other), Right: side(p.Photo), Dist: p.Dist})
	}
	s.render(w, "duplicates.html", "layout", d)
}

func (s *Server) counts(r *http.Request) countsJSON {
	var c countsJSON
	c.Visible, c.Hidden, _ = s.Store.CountPhotos(r.Context())
	c.Dups = s.Store.CountPossibleDuplicates(r.Context())
	return c
}

func (s *Server) dupResult(w http.ResponseWriter, r *http.Request, err error, okMsg string) {
	if err != nil {
		code := http.StatusInternalServerError
		msg := "Update failed"
		if errors.Is(err, store.ErrNotFound) {
			code, msg = http.StatusNotFound, "not found"
		} else {
			s.Logf("duplicates: %v", err)
		}
		if wantsJSON(r) {
			writeJSON(w, code, actionResult{Error: msg})
			return
		}
		redirectTo(w, r, pathDuplicates, msg, "")
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, actionResult{OK: true, Counts: s.counts(r)})
		return
	}
	redirectTo(w, r, pathDuplicates, okMsg, "grid")
}

func (s *Server) adminDupKeep(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id := r.PostForm.Get("id")
	if !idRe.MatchString(id) {
		s.dupResult(w, r, store.ErrNotFound, "")
		return
	}
	s.dupResult(w, r, s.Store.KeepBoth(r.Context(), id), "Kept both photos.")
}

func (s *Server) adminDupMerge(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	keep, drop := r.PostForm.Get("keep"), r.PostForm.Get("drop")
	if !idRe.MatchString(keep) || !idRe.MatchString(drop) || keep == drop {
		s.dupResult(w, r, store.ErrNotFound, "")
		return
	}
	s.dupResult(w, r, s.Store.MergePhotos(r.Context(), keep, drop), "Merged. The other copy is in Hidden photos if you want it back.")
}

var _ = time.Now
