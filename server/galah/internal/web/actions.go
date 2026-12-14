package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mjoconr/galah/internal/photos"
	"github.com/mjoconr/galah/internal/store"
)

// Admin views (all plain server-rendered GET routes).
const (
	pathPhotos   = "/admin/photos"
	pathHidden   = "/admin/hidden"
	pathWhatsApp = "/admin/whatsapp"
	pathGroups   = "/admin/groups"
	pathUpload   = "/admin/upload"
	pathSettings = "/admin/settings"
)

// redirectTo sends the browser back to a view (the no-JS flow of every POST), with an
// optional flash message and in-page anchor.
func redirectTo(w http.ResponseWriter, r *http.Request, path, msg, anchor string) {
	u := path
	if msg != "" {
		u += "?" + url.Values{"msg": {msg}}.Encode()
	}
	if anchor != "" {
		u += "#" + anchor
	}
	http.Redirect(w, r, u, http.StatusSeeOther)
}

func (s *Server) adminPair(w http.ResponseWriter, r *http.Request) {
	if s.WA == nil {
		redirectTo(w, r, pathWhatsApp, "WhatsApp is disabled on this server.", "")
		return
	}
	if err := s.WA.StartPairing(r.Context()); err != nil {
		redirectTo(w, r, pathWhatsApp, "Could not start pairing: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathWhatsApp, "Pairing started - scan the QR code in WhatsApp > Linked devices.", "")
}

func (s *Server) adminUnlink(w http.ResponseWriter, r *http.Request) {
	if s.WA == nil {
		redirectTo(w, r, pathWhatsApp, "WhatsApp is disabled on this server.", "")
		return
	}
	msg := "WhatsApp unlinked."
	if err := s.WA.Disconnect(); err != nil {
		msg = "Unlinked locally, but WhatsApp reported: " + err.Error()
	}
	redirectTo(w, r, pathWhatsApp, msg, "")
}

func (s *Server) adminGroups(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	enabled := map[string]bool{}
	for _, j := range r.PostForm["enabled"] {
		enabled[j] = true
	}
	names := map[string]string{}
	if s.WA != nil {
		if joined, err := s.WA.ListJoinedGroups(ctx); err == nil {
			for _, g := range joined {
				names[g.JID] = g.Name
			}
		}
	}
	include := map[string]bool{}
	for _, j := range r.PostForm["include_forwarded"] {
		include[j] = true
	}
	fwdForm := r.PostForm.Get("fwd_form") != "" // the page sent the per-group forwarded toggles
	n, requeued := 0, 0
	for _, jid := range r.PostForm["known"] {
		if !strings.HasSuffix(jid, "@g.us") { // only groups, never DMs
			continue
		}
		was := s.Store.IncludeForwarded(ctx, jid)
		if err := s.Store.UpsertGroup(ctx, store.WatchedGroup{JID: jid, Name: names[jid], Enabled: enabled[jid]}); err != nil {
			redirectTo(w, r, pathGroups, "Saving groups failed: "+err.Error(), "")
			return
		}
		if fwdForm && include[jid] != was {
			if err := s.Store.SetIncludeForwarded(ctx, jid, include[jid]); err != nil {
				redirectTo(w, r, pathGroups, "Saving groups failed: "+err.Error(), "")
				return
			}
			if include[jid] {
				if rec, ok := s.WA.(forwardedRecoverer); ok {
					i, v := rec.RecoverForwarded(ctx, jid)
					requeued += i + v
				}
			}
		}
		if enabled[jid] {
			n++
		}
	}
	if n > 0 && s.WA != nil {
		s.WA.KickBackfill() // history captured at pairing time is processed now that groups are ticked
	}
	msg := fmt.Sprintf("Saved. Watching %d group(s).", n)
	if requeued > 0 {
		msg += fmt.Sprintf(" Re-queued %d forwarded item(s) that were skipped earlier; they download in the background.", requeued)
	}
	redirectTo(w, r, pathGroups, msg, "")
}

var hhmm = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

func (s *Server) adminSettings(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	ns, ne := strings.TrimSpace(r.PostForm.Get("night_start")), strings.TrimSpace(r.PostForm.Get("night_end"))
	secs, err := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("slide_seconds")))
	switch {
	case !hhmm.MatchString(ns) || !hhmm.MatchString(ne):
		redirectTo(w, r, pathSettings, "Night times must look like 21:00 and 06:00.", "")
		return
	case err != nil || secs < 3 || secs > 3600:
		redirectTo(w, r, pathSettings, "Slide interval must be between 3 and 3600 seconds.", "")
		return
	}
	// The checkbox now means "include forwarded by default for newly ticked groups".
	skip := "true"
	if r.PostForm.Get("include_forwarded_default") != "" {
		skip = "false"
	}
	for k, v := range map[string]string{
		store.SettingNightStart: ns, store.SettingNightEnd: ne,
		store.SettingSlideSeconds: strconv.Itoa(secs), store.SettingSkipForwarded: skip,
	} {
		if err := s.Store.SetSetting(ctx, k, v); err != nil {
			redirectTo(w, r, pathSettings, "Saving failed: "+err.Error(), "")
			return
		}
	}
	redirectTo(w, r, pathSettings, "Frame settings saved.", "")
}

func (s *Server) adminRegenToken(w http.ResponseWriter, r *http.Request) {
	if _, err := s.Store.RegenerateToken(r.Context()); err != nil {
		redirectTo(w, r, pathFrames, "Could not regenerate token: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathFrames, "New token generated for the original frame. Update that frame's config - the old token no longer works.", "")
}

func (s *Server) adminUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		redirectTo(w, r, pathUpload, "Upload failed: "+err.Error(), "")
		return
	}
	defer r.MultipartForm.RemoveAll()
	files := r.MultipartForm.File["photo"]
	if len(files) == 0 {
		redirectTo(w, r, pathUpload, "Choose a photo first.", "")
		return
	}
	sender, caption := r.FormValue("sender"), r.FormValue("caption")
	frames, _ := s.Store.Frames(r.Context())
	chosen := map[string]bool{}
	for _, id := range r.MultipartForm.Value["frame"] {
		chosen[id] = true
	}
	assign := len(r.MultipartForm.Value["frames_set"]) > 0 // the form always sends it; absent = leave rules alone
	var added, dups int
	var errs []string
	for _, fh := range files {
		f, err := fh.Open()
		if err != nil {
			errs = append(errs, fh.Filename+": "+err.Error())
			continue
		}
		data, err := readAllLimit(f, maxUploadBytes)
		f.Close()
		if err != nil {
			errs = append(errs, fh.Filename+": "+err.Error())
			continue
		}
		p, err := s.Ingest.Ingest(r.Context(), data, photos.Meta{Source: "upload", Sender: sender, Caption: caption, TakenAt: time.Now()})
		switch {
		case err == nil:
			added++
			if assign { // the upload form is authoritative for which frames show this photo
				for _, f := range frames {
					if err := s.Store.SetFrameShown(r.Context(), f.ID, p.ID, chosen[f.ID]); err != nil {
						errs = append(errs, fh.Filename+": frame "+f.Name+": "+err.Error())
					}
				}
			}
		case errors.Is(err, store.ErrDuplicate):
			dups++
		default:
			errs = append(errs, fh.Filename+": "+err.Error())
		}
	}
	msg := fmt.Sprintf("Added %d photo(s).", added)
	if dups > 0 {
		msg += fmt.Sprintf(" %d already existed.", dups)
	}
	if len(errs) > 0 {
		msg += " Problems: " + strings.Join(errs, "; ")
	}
	redirectTo(w, r, pathUpload, msg, "")
}

// wantsJSON is true for the fetch() variant of a POST (Accept: application/json).
func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

// countsJSON are the sidebar badge numbers, returned by every fetch() action.
type countsJSON struct {
	Visible int `json:"visible"`
	Hidden  int `json:"hidden"`
	Dups    int `json:"dups"`
}

// actionResult is the JSON body of a fetch() hide/restore/duplicate action.
type actionResult struct {
	OK     bool       `json:"ok"`
	ID     string     `json:"id,omitempty"`
	Hidden bool       `json:"hidden"`
	Counts countsJSON `json:"counts"`
	Error  string     `json:"error,omitempty"`
}

// adminHide hides or restores one photo. Two variants share the same Origin /
// Sec-Fetch-Site check (done by s.admin):
//   - fetch(): "Accept: application/json" gets 200 {"ok":true,...counts} or a JSON error;
//   - plain form post (no JS): 303 back to the same view, anchored at the next photo.
func (s *Server) adminHide(hide bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		_ = r.ParseForm()
		fail := func(code int, msg string) {
			if wantsJSON(r) {
				writeJSON(w, code, actionResult{Error: msg})
				return
			}
			if code == http.StatusNotFound {
				s.notFound(w, r)
				return
			}
			redirectTo(w, r, viewPath(r.PostForm.Get("view")), msg, "")
		}
		if !idRe.MatchString(id) {
			fail(http.StatusNotFound, "not found")
			return
		}
		if err := s.Store.SetHidden(r.Context(), id, hide); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				fail(http.StatusNotFound, "not found")
				return
			}
			s.Logf("hide %s: %v", id, err)
			fail(http.StatusInternalServerError, "Update failed")
			return
		}
		if wantsJSON(r) {
			writeJSON(w, http.StatusOK, actionResult{OK: true, ID: id, Hidden: hide, Counts: s.counts(r)})
			return
		}
		anchor := "grid"
		if next := r.PostForm.Get("next"); idRe.MatchString(next) {
			anchor = "p-" + next
		}
		redirectTo(w, r, viewPath(r.PostForm.Get("view")), "", anchor)
	}
}

func viewPath(view string) string {
	if view == "hidden" {
		return pathHidden
	}
	return pathPhotos
}

// photosURL is a Photos / Hidden view URL carrying its filter (and, optionally, a cursor).
func photosURL(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}
