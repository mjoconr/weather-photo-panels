package web

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/mjoconr/galah/internal/store"
)

// Admin views for frames and duplicates.
const (
	pathFrames     = "/admin/frames"
	pathDuplicates = "/admin/duplicates"
)

// ---- the frame API (token -> frame) ----

// frameHandler is an API handler that already knows which frame the bearer token is.
type frameHandler func(w http.ResponseWriter, r *http.Request, f store.Frame)

// requireToken maps the bearer token to its frame: a paired panel's own token (see
// pairing.go), or a frame's shared token (every frame has its own; the first frame
// carries the pre-frames device token, so old firmware keeps working).
func (s *Server) requireToken(next frameHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		var f store.Frame
		if ok {
			f, ok = s.Store.FrameForToken(r.Context(), strings.TrimSpace(got))
		}
		if !ok {
			if n, _ := s.Store.Frames(r.Context()); len(n) == 0 {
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

// ---- admin: frames ----

type frameRow struct {
	ID      string
	Name    string
	Photos  int
	Summary string
	Weather int // weather-library photos on this frame
}

type pick struct {
	Value   string
	Label   string
	Detail  string
	Count   int
	Checked bool
}

type frameDetail struct {
	ID, Name, Token, Endpoint string
	AllGroups, Uploads        bool
	Chats                     []pick
	Senders                   []pick
	Photos                    int
	Weather                   int // weather-library photos on this frame
	CanDelete                 bool
}

func ruleSummary(f store.Frame) string {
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

func (s *Server) adminFramesPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := s.base(r, "frames", "Frames", "Each photo frame has its own token and its own choice of groups and people. Hiding a photo removes it from every frame.")
	frames, _ := s.Store.Frames(ctx)
	for _, f := range frames {
		d.Frames = append(d.Frames, frameRow{ID: f.ID, Name: f.Name, Photos: s.Store.CountFramePhotos(ctx, f), Summary: ruleSummary(f),
			Weather: s.Store.CountFrameWeatherPhotos(ctx, f)})
	}
	s.render(w, "frames.html", "layout", d)
}

func (s *Server) adminFramePage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f, ok, err := s.Store.Frame(ctx, r.PathValue("id"))
	if err != nil || !ok {
		s.notFound(w, r)
		return
	}
	d := s.base(r, "frames", f.Name, "Choose which photos this frame shows. A photo is shown when any of its sources (a group and sender it came from, or an upload) matches.")
	fd := &frameDetail{ID: f.ID, Name: f.Name, Token: f.Token, AllGroups: f.AllGroups, Uploads: f.IncludeUploads, Photos: s.Store.CountFramePhotos(ctx, f), Weather: s.Store.CountFrameWeatherPhotos(ctx, f)}
	frames, _ := s.Store.Frames(ctx)
	fd.CanDelete = len(frames) > 1
	fd.Endpoint = s.apiURL(r)

	// groups: every chat with photos, every ticked group, and whatever the frame already names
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
	d.Frame = fd
	s.render(w, "frame.html", "layout", d)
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

func (s *Server) frameFlash(w http.ResponseWriter, r *http.Request, id, msg string) {
	if id == "" {
		redirectTo(w, r, pathFrames, msg, "")
		return
	}
	redirectTo(w, r, pathFrames+"/"+id, msg, "")
}

func (s *Server) adminFrameCreate(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f, err := s.Store.CreateFrame(r.Context(), r.PostForm.Get("name"))
	if err != nil {
		s.frameFlash(w, r, "", "Could not add the frame: "+err.Error())
		return
	}
	s.frameFlash(w, r, f.ID, "Frame added. Choose which groups it shows, then give the frame its token.")
}

func (s *Server) adminFrameRename(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id := r.PathValue("id")
	switch err := s.Store.RenameFrame(r.Context(), id, r.PostForm.Get("name")); {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r)
	case err != nil:
		s.frameFlash(w, r, id, err.Error())
	default:
		s.frameFlash(w, r, id, "Renamed.")
	}
}

func (s *Server) adminFrameRules(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id := r.PathValue("id")
	f := r.PostForm
	err := s.Store.SetFrameRules(r.Context(), id, f.Get("all_groups") != "", f.Get("uploads") != "", f["chat"], f["sender"])
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r)
	case err != nil:
		s.frameFlash(w, r, id, "Saving failed: "+err.Error())
	default:
		s.frameFlash(w, r, id, "Saved. The frame picks the change up at its next refresh.")
	}
}

func (s *Server) adminFrameToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	switch _, err := s.Store.RegenerateFrameToken(r.Context(), id); {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r)
	case err != nil:
		s.frameFlash(w, r, id, "Could not regenerate the token: "+err.Error())
	default:
		s.frameFlash(w, r, id, "New token generated. Give it to this frame - the old one no longer works.")
	}
}

func (s *Server) adminFrameDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	switch err := s.Store.DeleteFrame(r.Context(), id); {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r)
	case errors.Is(err, store.ErrLastFrame):
		s.frameFlash(w, r, id, "The last frame cannot be deleted.")
	case err != nil:
		s.frameFlash(w, r, id, "Delete failed: "+err.Error())
	default:
		s.frameFlash(w, r, "", "Frame deleted.")
	}
}

// ---- admin: one photo's sources and frames (feeds the large-photo dialog) ----

type infoSource struct {
	Chat    string `json:"chat"`
	Type    string `json:"type"`
	Sender  string `json:"sender"`
	Message string `json:"message"`
	Account string `json:"account"`
	When    string `json:"when"`
}

type infoFrame struct {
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
	Frames   []infoFrame  `json:"frames"`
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
	info := photoInfo{OK: true, ID: id, Hidden: p.Hidden, DupState: p.DupState, Sources: []infoSource{}, Frames: []infoFrame{}}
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
	states, _ := s.Store.FrameStates(ctx, id)
	for _, st := range states {
		info.Frames = append(info.Frames, infoFrame{ID: st.Frame.ID, Name: st.Frame.Name, Shown: st.Shown, ByRule: st.RuleMatch, Override: st.Override})
	}
	return info, http.StatusOK
}

func (s *Server) adminPhotoInfo(w http.ResponseWriter, r *http.Request) {
	info, code := s.buildInfo(r, r.PathValue("id"))
	writeJSON(w, code, info)
}

// adminPhotoFrames shows or stops showing one photo on one frame (a per-photo override;
// no override is stored when the frame's rule already gives that answer).
func (s *Server) adminPhotoFrames(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id := r.PathValue("id")
	frame, shown := r.PostForm.Get("frame"), r.PostForm.Get("shown") == "1"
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
	if err := s.Store.SetFrameShown(r.Context(), frame, id, shown); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(http.StatusNotFound, "no such frame")
			return
		}
		s.Logf("frame toggle: %v", err)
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
