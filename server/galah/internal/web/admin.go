package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/mjoconr/galah/internal/store"
	"github.com/mjoconr/galah/internal/whatsapp"
)

//go:embed static/*
var staticFS embed.FS

// photosPageSize is how many thumbnails one page / "Load more" request returns.
const photosPageSize = 48

type groupRow struct {
	JID     string
	Name    string
	Enabled bool
	Joined  bool

	Backfill store.BackfillCounts // history photos found at pairing time
	Videos   store.VideoCounts    // archived videos (kept on disk, not shown on frames)

	Stats            store.ChatStats // photos held from this chat
	NotStored        int             // media messages from this chat recorded as not downloaded
	LastPhoto        string
	NotStoredQS      string
	Live             store.LivePhotoCounts
	IncludeForwarded bool // keep forwarded photos and videos of this group
}

type photoRow struct {
	ID       string
	Sender   string
	Group    string
	Caption  string
	When     string
	Source   string
	Hidden   bool
	Next     string // id of the following card: the no-JS redirect anchor after hide/restore
	Sources  int    // how many places this photo came from
	Possible bool   // flagged as a possible duplicate
}

// filterState is the Photos/Hidden filter bar (all values are query parameters).
type filterState struct {
	Frame, Chat, Sender string
	Active              bool
}

type adminData struct {
	Active  string // sidebar key: photos hidden whatsapp groups upload settings
	Title   string // H2
	Lede    string // muted helper line
	Msg     string
	Ver     string // asset cache-buster
	Refresh bool
	Visible int
	Hidden  int
	Dups    int

	// WhatsApp / groups
	WAEnabled  bool
	Status     whatsapp.Status
	QR         template.URL
	Groups     []groupRow
	GroupsNote string

	// frames, duplicates, filters
	Frames        []frameRow
	Frame         *frameDetail
	Pairs         []pairRow
	UploadFrames  []pick
	FilterFrames  []store.Frame
	FilterChats   []store.ChatInfo
	FilterSenders []store.SenderInfo
	Filter        filterState

	// frame settings
	APIURL        string
	NightStart    string
	NightEnd      string
	SlideSeconds  int
	SkipForwarded bool
	Timezone      string

	// not downloaded
	Skipped     []skipRow
	SkipChats   []pick
	SkipReasons []reasonPick
	SkipChat    string
	SkipReason  string
	SkipState   string
	SkipExport  string
	SkipRetryOn bool
	SkipTotal   int

	// photos
	View     string // "photos" or "hidden"
	ViewPath string
	Photos   []photoRow
	MoreURL  string // next page, "" when there is none
	Paged    bool   // showing an older page (?after=...)
}

var pageFiles = []string{"photos.html", "whatsapp.html", "groups.html", "skipped.html", "upload.html", "settings.html", "frames.html", "frame.html", "duplicates.html"}

// parseTemplates builds one template set per page (each = layout.html + the page).
func parseTemplates() (map[string]*template.Template, error) {
	out := map[string]*template.Template{}
	for _, f := range pageFiles {
		t, err := template.ParseFS(tplFS, "templates/layout.html", "templates/"+f)
		if err != nil {
			return nil, err
		}
		out[f] = t
	}
	return out, nil
}

// assetVersion hashes the embedded CSS/JS so the browser can cache them "forever" and
// still pick up a new build.
func assetVersion() string {
	h := sha256.New()
	for _, n := range []string{"static/admin.css", "static/admin.js"} {
		b, _ := staticFS.ReadFile(n)
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:10]
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	var ctype string
	switch name {
	case "admin.css":
		ctype = "text/css; charset=utf-8"
	case "admin.js":
		ctype = "text/javascript; charset=utf-8"
	default:
		s.notFound(w, r)
		return
	}
	b, err := staticFS.ReadFile("static/" + name)
	if err != nil {
		s.notFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ctype)
	if r.URL.Query().Get("v") == s.ver {
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	_, _ = w.Write(b)
}

// base fills what every view needs: flash message, sidebar counts, asset version.
func (s *Server) base(r *http.Request, active, title, lede string) *adminData {
	d := &adminData{Active: active, Title: title, Lede: lede, Msg: r.URL.Query().Get("msg"), Ver: s.ver, Timezone: s.Timezone}
	d.Visible, d.Hidden, _ = s.Store.CountPhotos(r.Context())
	d.Dups = s.Store.CountPossibleDuplicates(r.Context())
	return d
}

func (s *Server) render(w http.ResponseWriter, page, tmpl string, d *adminData) {
	var buf bytes.Buffer
	if err := s.tpl[page].ExecuteTemplate(&buf, tmpl, d); err != nil {
		s.Logf("admin template %s: %v", page, err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

// adminIndex keeps old /admin links (and ?filter=hidden) working.
func (s *Server) adminIndex(w http.ResponseWriter, r *http.Request) {
	path := pathPhotos
	if r.URL.Query().Get("filter") == "hidden" {
		path = pathHidden
	}
	redirectTo(w, r, path, r.URL.Query().Get("msg"), "")
}

// adminPhotos serves the Photos (visible) and Hidden photos views. "?after=<cursor>" gives
// older pages; adding "&fragment=1" (what "Load more" fetches) returns just the cards.
func (s *Server) adminPhotos(hidden bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		filter, view, path := store.FilterVisible, "photos", pathPhotos
		d := s.base(r, "photos", "Photos", "Newest first. Click a photo to see it large; Hide removes it from the frame and the API.")
		if hidden {
			filter, view, path = store.FilterHidden, "hidden", pathHidden
			d.Active, d.Title = "hidden", "Hidden photos"
			d.Lede = "Hidden photos never reach the frame. Restore puts one back."
		}
		d.View, d.ViewPath = view, path
		var after *store.PhotoCursor
		if c, ok := store.ParsePhotoCursor(r.URL.Query().Get("after")); ok {
			after, d.Paged = &c, true
		}
		pq := store.PhotoQuery{Filter: filter}
		keep := url.Values{} // the filter, carried through "Load more" and the paging links
		d.FilterFrames, _ = s.Store.Frames(ctx)
		if id := r.URL.Query().Get("frame"); id != "" {
			for i := range d.FilterFrames {
				if d.FilterFrames[i].ID == id {
					pq.Frame = &d.FilterFrames[i]
					d.Filter.Frame = id
					keep.Set("frame", id)
				}
			}
		}
		if v := r.URL.Query().Get("group"); v != "" {
			pq.ChatJID, d.Filter.Chat = v, v
			keep.Set("group", v)
		}
		if v := r.URL.Query().Get("sender"); v != "" {
			pq.SenderKey, d.Filter.Sender = v, v
			keep.Set("sender", v)
		}
		d.Filter.Active = len(keep) > 0
		d.FilterChats, _ = s.Store.ChatsSeen(ctx)
		d.FilterSenders, _ = s.Store.SendersSeen(ctx, false)
		d.ViewPath = photosURL(path, keep) // "back to the newest photos" keeps the filter
		list, more, err := s.Store.ListPhotosPage(ctx, pq, photosPageSize, after)
		if err != nil {
			s.Logf("admin photos: %v", err)
			http.Error(w, "database error", http.StatusInternalServerError)
			return
		}
		ids := make([]string, len(list))
		for i, p := range list {
			ids[i] = p.ID
		}
		srcCount, _ := s.Store.SourceCounts(ctx, ids)
		for i, p := range list {
			row := photoRow{
				ID: p.ID, Sender: p.Sender, Group: p.GroupName, Caption: p.Caption, Source: p.Source, Hidden: p.Hidden,
				When: p.TakenAt.In(s.loc).Format("2 Jan 2006 3:04 PM"), Sources: srcCount[p.ID], Possible: p.DupState == "possible",
			}
			if i+1 < len(list) {
				row.Next = list[i+1].ID
			}
			d.Photos = append(d.Photos, row)
		}
		if more {
			next := url.Values{}
			for k, v := range keep {
				next[k] = v
			}
			next.Set("after", store.CursorOf(list[len(list)-1]).String())
			d.MoreURL = photosURL(path, next)
		}
		if r.URL.Query().Get("fragment") == "1" {
			s.render(w, "photos.html", "fragment", d)
			return
		}
		s.render(w, "photos.html", "layout", d)
	}
}

func (s *Server) adminWhatsApp(w http.ResponseWriter, r *http.Request) {
	d := s.base(r, "whatsapp", "WhatsApp", "Link galah to your WhatsApp as a companion device. It only reads photos from the groups you tick, and never sends or marks anything read.")
	d.WAEnabled = s.WA != nil
	if s.WA != nil {
		d.Status = s.WA.Status()
		if png, ok := s.WA.CurrentQRPNG(); ok {
			d.QR = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
		}
		d.Refresh = d.Status.State == whatsapp.StatePairing || d.Status.State == whatsapp.StateConnecting
	}
	s.render(w, "whatsapp.html", "layout", d)
}

func (s *Server) adminGroupsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := s.base(r, "groups", "Groups", "Tick the WhatsApp groups whose photos should appear on the frame, then save. History backfill shows photos found from before pairing.")
	d.WAEnabled = s.WA != nil

	known, _ := s.Store.Groups(ctx)
	rows := map[string]*groupRow{}
	var order []string
	for _, g := range known {
		rows[g.JID] = &groupRow{JID: g.JID, Name: g.Name, Enabled: g.Enabled, IncludeForwarded: g.IncludeForwarded}
		order = append(order, g.JID)
	}
	backfill, _ := s.Store.BackfillCounts(ctx)
	videos, _ := s.Store.VideoCountsByChat(ctx)
	stats, _ := s.Store.ChatPhotoStats(ctx)
	skipped, _ := s.Store.SkippedCounts(ctx)
	livePhotos, _ := s.Store.LivePhotoCountsByChat(ctx)
	for jid, c := range backfill { // groups seen only in history sync still need a tick box
		if _, ok := rows[jid]; !ok && c.Any() {
			rows[jid] = &groupRow{JID: jid}
			order = append(order, jid)
		}
	}
	for jid, c := range videos { // likewise for a group that has only videos
		if _, ok := rows[jid]; !ok && c.Any() {
			rows[jid] = &groupRow{JID: jid}
			order = append(order, jid)
		}
	}
	if s.WA != nil {
		d.Status = s.WA.Status()
		d.Refresh = d.Status.State == whatsapp.StatePairing || d.Status.State == whatsapp.StateConnecting
		if d.Status.Connected {
			if joined, err := s.WA.ListJoinedGroups(ctx); err != nil {
				d.GroupsNote = "Could not list groups: " + err.Error()
			} else {
				for _, g := range joined {
					row, ok := rows[g.JID]
					if !ok {
						row = &groupRow{JID: g.JID}
						rows[g.JID] = row
						order = append(order, g.JID)
					}
					row.Name, row.Joined = g.Name, true
				}
			}
		} else if d.Status.Paired {
			d.GroupsNote = "Connect WhatsApp to refresh the group list."
		}
	}
	defInclude := !s.Store.SkipForwarded(ctx) // groups without a row yet follow the default
	knownJIDs := map[string]bool{}
	for _, g := range known {
		knownJIDs[g.JID] = true
	}
	for _, jid := range order {
		row := *rows[jid]
		if !knownJIDs[jid] {
			row.IncludeForwarded = defInclude
		}
		row.Backfill = backfill[jid]
		row.Videos = videos[jid]
		row.Stats = stats[jid]
		row.NotStored = skipped[jid]
		row.Live = livePhotos[jid]
		if !row.Stats.LastPhoto.IsZero() {
			row.LastPhoto = row.Stats.LastPhoto.In(s.loc).Format("2 Jan 2006 3:04 PM")
		}
		row.NotStoredQS = url.Values{"chat": {jid}}.Encode()
		d.Groups = append(d.Groups, row)
	}
	sortGroups(d.Groups)
	s.render(w, "groups.html", "layout", d)
}

func (s *Server) adminUploadPage(w http.ResponseWriter, r *http.Request) {
	d := s.base(r, "upload", "Upload", "Add photos by hand, for example from your phone. They are rendered for the frame exactly like WhatsApp photos.")
	frames, _ := s.Store.Frames(r.Context())
	for _, f := range frames {
		d.UploadFrames = append(d.UploadFrames, pick{Value: f.ID, Label: f.Name, Checked: f.IncludeUploads})
	}
	s.render(w, "upload.html", "layout", d)
}

func (s *Server) adminSettingsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := s.base(r, "settings", "Frame settings", "When the screen sleeps, how fast the slideshow advances, and which WhatsApp photos are kept. These apply to every frame.")
	d.NightStart, _ = s.Store.Setting(ctx, store.SettingNightStart, "21:00")
	d.NightEnd, _ = s.Store.Setting(ctx, store.SettingNightEnd, "06:00")
	d.SlideSeconds = s.Store.SlideSeconds(ctx)
	d.SkipForwarded = s.Store.SkipForwarded(ctx)
	d.APIURL = s.apiURL(r)
	s.render(w, "settings.html", "layout", d)
}

func sortGroups(g []groupRow) {
	sort.SliceStable(g, func(i, j int) bool { return lessGroup(g[i], g[j]) })
}

func lessGroup(a, b groupRow) bool {
	if a.Enabled != b.Enabled {
		return a.Enabled
	}
	return strings.ToLower(a.Name) < strings.ToLower(b.Name)
}
