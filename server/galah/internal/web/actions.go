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
	pathWeather  = "/admin/weather"
	pathWhatsApp = "/admin/whatsapp"
	pathAccounts = "/admin/accounts"
	pathGroups   = "/admin/groups"
	pathUpload   = "/admin/upload"
	pathSettings = "/admin/settings"
)

// redirectTo sends the browser back to a view (the no-JS flow of every POST), with an
// optional flash message and in-page anchor.
func redirectTo(w http.ResponseWriter, r *http.Request, path, msg, anchor string) {
	u := path
	if msg != "" {
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + url.Values{"msg": {msg}}.Encode()
	}
	if anchor != "" {
		u += "#" + anchor
	}
	http.Redirect(w, r, u, http.StatusSeeOther)
}

func (s *Server) adminPair(w http.ResponseWriter, r *http.Request) {
	if s.WA == nil {
		redirectTo(w, r, pathAccounts, "WhatsApp is disabled on this server.", "")
		return
	}
	if err := s.WA.StartPairing(r.Context()); err != nil {
		redirectTo(w, r, pathAccounts, "Could not start pairing: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathAccounts, "Pairing started - scan the QR code in WhatsApp > Linked devices. Accounts already linked are not changed.", "")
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
	redirectTo(w, r, pathSettings, "Feed settings saved.", "")
}

func (s *Server) adminRegenToken(w http.ResponseWriter, r *http.Request) {
	if _, err := s.Store.RegenerateToken(r.Context()); err != nil {
		redirectTo(w, r, pathFeeds, "Could not regenerate token: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathFeeds, "New token generated for the original feed. Update that feed's config - the old token no longer works.", "")
}

func (s *Server) adminUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	wantsJSON := strings.Contains(r.Header.Get("Accept"), "application/json")
	fail := func(code int, msg string) {
		if wantsJSON {
			writeJSON(w, code, uploadResult{Message: msg, Errors: []string{msg}})
			return
		}
		redirectTo(w, r, pathUpload, msg, "")
	}
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		fail(http.StatusBadRequest, "Upload failed: "+err.Error())
		return
	}
	defer r.MultipartForm.RemoveAll()
	files := r.MultipartForm.File["photo"]
	if len(files) == 0 {
		fail(http.StatusBadRequest, "Choose a photo first.")
		return
	}
	sender, caption := r.FormValue("sender"), r.FormValue("caption")
	condition, daypart := tagValue(r.FormValue("condition")), tagValue(r.FormValue("daypart"))
	// The upload form's dropdowns send known values or ""; anything else is refused.
	if !knownTag(weatherConditions, condition) || !knownTag(weatherDayparts, daypart) {
		fail(http.StatusBadRequest, "Choose a weather condition and time of day from the lists.")
		return
	}
	feeds, _ := s.Store.Feeds(r.Context())
	byID := map[string]store.Feed{}
	for _, f := range feeds {
		byID[f.ID] = f
	}
	chosen := map[string]bool{}
	chosenIDs := r.MultipartForm.Value["feed"]
	if len(r.MultipartForm.Value["feeds_set"]) == 0 && len(r.MultipartForm.Value["frames_set"]) > 0 {
		chosenIDs = r.MultipartForm.Value["frame"] // upload form opened before the rename
	}
	chosenIDs = append(append([]string{}, chosenIDs...), r.MultipartForm.Value["also"]...)
	explicit := len(r.MultipartForm.Value["feed_choice"]) > 0 // the revamped form always sends it
	var chosenNames []string
	for _, id := range chosenIDs {
		f, ok := byID[id]
		if !ok {
			if explicit {
				fail(http.StatusBadRequest, "That feed no longer exists. Reload the page and choose a feed.")
				return
			}
			continue
		}
		if !chosen[id] {
			chosen[id] = true
			chosenNames = append(chosenNames, "\u201c"+f.Name+"\u201d")
		}
	}
	if explicit && len(chosen) == 0 {
		fail(http.StatusBadRequest, "Choose which feed these photos go to. Nothing was uploaded.")
		return
	}
	assign := len(r.MultipartForm.Value["feeds_set"]) > 0 || len(r.MultipartForm.Value["frames_set"]) > 0 // the form always sends it; absent = leave rules alone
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
		o, err := s.Ingest.IngestOutcome(r.Context(), data, photos.Meta{Source: "upload", Sender: sender, Caption: caption, TakenAt: time.Now()})
		id := ""
		dup := false
		switch {
		case err == nil && o.Status != photos.StatusKnown:
			added++
			id = o.Photo.ID
		case err == nil || errors.Is(err, store.ErrDuplicate):
			dups++
			dup = true
			id = o.Existing // already held: still tag it and put it on the chosen feeds
		}
		if id != "" {
			if condition != "" || daypart != "" {
				if err := s.Store.SetPhotoTags(r.Context(), id, condition, daypart); err != nil {
					errs = append(errs, fh.Filename+": tags: "+err.Error())
				}
			}
			if assign { // the upload form is authoritative for which feeds show this photo
				for _, f := range feeds {
					if dup && explicit {
						// A photo already held keeps where it is shown; only add the chosen feeds.
						if !chosen[f.ID] {
							continue
						}
						if err := s.Store.SetFeedShown(r.Context(), f.ID, id, true); err != nil {
							errs = append(errs, fh.Filename+": feed "+f.Name+": "+err.Error())
						}
						continue
					}
					if err := s.Store.SetFeedShown(r.Context(), f.ID, id, chosen[f.ID]); err != nil {
						errs = append(errs, fh.Filename+": feed "+f.Name+": "+err.Error())
					}
				}
			}
		}
		if err != nil && !errors.Is(err, store.ErrDuplicate) {
			errs = append(errs, fh.Filename+": "+uploadProblem(fh.Filename, err))
		}
	}
	msg := fmt.Sprintf("Added %d photo(s).", added)
	if len(chosenNames) > 0 {
		msg = fmt.Sprintf("Added %d photo(s) to %s.", added, strings.Join(chosenNames, " and "))
	}
	if dups > 0 {
		msg += fmt.Sprintf(" %d already existed.", dups)
	}
	if len(errs) > 0 {
		msg += " Problems: " + strings.Join(errs, "; ")
	}
	if condition != "" || daypart != "" {
		msg += " Weather tags set: the photos are in Weather library."
	}
	if wantsJSON {
		writeJSON(w, http.StatusOK, uploadResult{Added: added, Duplicates: dups, Errors: errs, Message: msg})
		return
	}
	back := pathUpload
	if explicit && len(chosen) == 1 {
		back += "?feed=" + url.QueryEscape(chosenIDs[0]) // keep the chosen feed for the next upload
	}
	redirectTo(w, r, back, msg, "")
}

// uploadResult is the JSON reply to an upload sent by the page's script.
type uploadResult struct {
	Added      int      `json:"added"`
	Duplicates int      `json:"duplicates"`
	Errors     []string `json:"errors,omitempty"`
	Message    string   `json:"message"`
}

// uploadProblem turns a decode failure into a short explanation.
func uploadProblem(name string, err error) string {
	if errors.Is(err, photos.ErrUnsupported) {
		return "not a supported image (use JPEG, PNG, WebP or HEIC): " + err.Error()
	}
	return err.Error()
}

// Weather tag values the 7" panel understands (firmware/main/photo_match.c).
var (
	weatherConditions = []tagChoice{{"clear", "clear"}, {"partlycloudy", "partly cloudy"}, {"overcast", "overcast"},
		{"rain", "rain"}, {"storm", "storm"}, {"fog", "fog"}, {"winddust", "wind/dust"}}
	weatherDayparts = []tagChoice{{"dawn", "dawn"}, {"morning", "morning"}, {"midday", "midday"},
		{"golden", "golden hour"}, {"dusk", "dusk"}, {"night", "night"}}
)

type tagChoice struct{ Value, Label string }

func knownTag(list []tagChoice, v string) bool {
	if v == "" {
		return true
	}
	for _, c := range list {
		if c.Value == v {
			return true
		}
	}
	return false
}

// tagChoices lists the known values, plus current when it is some other stored value.
func tagChoices(list []tagChoice, current string) []tagChoice {
	out := append([]tagChoice(nil), list...)
	if current != "" && !knownTag(list, current) {
		out = append(out, tagChoice{current, current})
	}
	return out
}

// adminWeatherTags re-tags one weather-library photo from its card.
func (s *Server) adminWeatherTags(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id := r.PostForm.Get("id")
	back := pathWeather
	if f := formFeed(r.PostForm); f != "" {
		back += "?" + url.Values{"feed": {f}}.Encode()
	}
	condition, daypart := tagValue(r.PostForm.Get("condition")), tagValue(r.PostForm.Get("daypart"))
	if !idRe.MatchString(id) {
		redirectTo(w, r, back, "No such photo.", "")
		return
	}
	oldC, oldD, _ := s.Store.PhotoTags(r.Context(), id)
	// a stored value outside the lists may be kept, but not introduced
	if (!knownTag(weatherConditions, condition) && condition != oldC) || (!knownTag(weatherDayparts, daypart) && daypart != oldD) {
		redirectTo(w, r, back, "Choose a weather condition and time of day from the lists.", "")
		return
	}
	if err := s.Store.ReplacePhotoTags(r.Context(), id, condition, daypart); err != nil {
		redirectTo(w, r, back, "Could not save the tags: "+err.Error(), "")
		return
	}
	msg := "Tags saved."
	if condition == "" && daypart == "" {
		msg = "Tags cleared: the photo is back with the family photos."
	}
	redirectTo(w, r, back, msg, "")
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
	if view == "weather" {
		return pathWeather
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

// tagValue normalises an upload tag: lowercase letters, digits and "_", at most 32.
func tagValue(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if len(v) > 32 {
		return ""
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return ""
		}
	}
	return v
}

// adminWeather is the Photos view limited to the weather library.
func (s *Server) adminWeather(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	q.Set("library", "weather")
	r.URL.RawQuery = q.Encode()
	s.adminPhotos(false)(w, r)
}
