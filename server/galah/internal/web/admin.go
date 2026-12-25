package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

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
	Videos   store.VideoCounts    // archived videos (kept on disk, not shown on feeds)

	Stats            store.ChatStats // photos held from this chat
	NotStored        int             // media messages from this chat recorded as not downloaded
	LastPhoto        string
	NotStoredQS      string
	Live             store.LivePhotoCounts
	IncludeForwarded bool // keep forwarded photos and videos of this group

	Account     string // linked account this row belongs to
	AccountName string
	Key         string // form value: account|jid
}

type photoRow struct {
	ID                      string
	Sender                  string
	Group                   string
	Caption                 string
	When                    string
	Source                  string
	Hidden                  bool
	Next                    string // id of the following card: the no-JS redirect anchor after hide/restore
	Sources                 int    // how many places this photo came from
	Possible                bool   // flagged as a possible duplicate
	Weather                 bool   // weather-library photo
	Tags                    string // "clear · dawn" for weather-library photos
	Condition, Daypart      string
	CondChoices, DayChoices []tagChoice
	LabelText               string // primary label as it reads for this photo, e.g. "Sam aged 6 weeks"
	Forwarded               bool   // came in as a forwarded WhatsApp photo
	FrameCaption            string // caption the frame shows (label + description)
	ShownSender             string // sender the frame shows (override or original)
}

// filterState is the Photos/Hidden filter bar (all values are query parameters).
type filterState struct {
	Feed, Chat, Sender string
	Condition, Daypart string
	Label              string // primary label id, or "none"
	Active             bool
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
	WAEnabled     bool
	Status        whatsapp.Status
	QR            template.URL
	Groups        []groupRow
	GroupsBack    string // form target with the account filter kept
	AccountPicks  []accountPick
	AccountFilter string
	ShowAccounts  bool
	HiddenGroups  []groupRow // rows hidden by the account filter, re-submitted unchanged

	Accounts   []acctRow
	Warnings   []string
	GroupsNote string

	// feeds, duplicates, filters
	Feeds         []feedRow
	Feed          *feedDetail
	Pairs         []pairRow
	UploadFeeds   []pick
	FilterFeeds   []store.Feed
	Weather       int              // sidebar badge: weather-library photos
	Conditions    []store.TagCount // weather library filters
	Dayparts      []store.TagCount
	FeedFiltered  bool // a single feed is selected
	FilterChats   []store.ChatInfo
	FilterSenders []store.SenderInfo
	Filter        filterState
	Labels        []labelAdminRow // "Manage labels" panel
	LabelChoices  []labelChoice   // primary label filter
	ShowLabels    bool            // the labels panel and filter (Photos and Hidden, not the weather library)

	// firmware (OTA)
	Firmware *firmwarePage

	// panel pairing
	Pairing *pairingPage

	// feed settings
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

	// upload: weather tag choices
	UploadConditions []tagChoice
	UploadDayparts   []tagChoice
	UploadLocked     bool // opened from one feed (?feed=ID): that feed is shown as a banner
	UploadLockedName string

	// photos
	View     string // "photos" or "hidden"
	ViewPath string
	Photos   []photoRow
	MoreURL  string // next page, "" when there is none
	Paged    bool   // showing an older page (?after=...)
}

var pageFiles = []string{"photos.html", "accounts.html", "groups.html", "skipped.html", "upload.html", "settings.html", "feeds.html", "feed.html", "duplicates.html", "firmware.html", "pairing.html"}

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
	for _, n := range []string{"static/admin.css", "static/admin.js", "static/upload.js",
		"static/icon.svg", "static/icon-32.png", "static/icon-180.png", "static/icon-512.png", "static/favicon.ico"} {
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
	case "admin.js", "upload.js":
		ctype = "text/javascript; charset=utf-8"
	case "icon.svg", "icon-32.png", "icon-180.png", "icon-512.png", "favicon.ico":
		var b []byte
		ctype, b = iconFile(name)
		w.Header().Set("Content-Type", ctype)
		if r.URL.Query().Get("v") == s.ver {
			w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		_, _ = w.Write(b)
		return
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
	d.Weather = s.Store.CountWeatherPhotos(r.Context())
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
		d := s.base(r, "photos", "Photos", "Family photos, newest first. Weather-library photos are in Weather library. Click a photo to see it large; Hide removes it from the feed and the API.")
		weather := r.URL.Query().Get("library") == "weather" && !hidden
		if weather {
			view, path = "weather", pathWeather
			d.Active, d.Title = "weather", "Weather library"
			d.Lede = "Photos uploaded for the weather panels, kept apart from the family photos. Filter by condition and time of day."
		}
		if hidden {
			filter, view, path = store.FilterHidden, "hidden", pathHidden
			d.Active, d.Title = "hidden", "Hidden photos"
			d.Lede = "Hidden photos never reach the feed. Restore puts one back."
		}
		d.View, d.ViewPath = view, path
		var after *store.PhotoCursor
		if c, ok := store.ParsePhotoCursor(r.URL.Query().Get("after")); ok {
			after, d.Paged = &c, true
		}
		pq := store.PhotoQuery{Filter: filter}
		if weather {
			pq.Weather = store.WeatherOnly
		}
		keep := url.Values{} // the filter, carried through "Load more" and the paging links
		d.FilterFeeds, _ = s.Store.Feeds(ctx)
		id := r.URL.Query().Get("feed")
		if id == "" {
			id = r.URL.Query().Get("frame") // old bookmarks from before feeds
		}
		if id != "" {
			for i := range d.FilterFeeds {
				if d.FilterFeeds[i].ID == id {
					pq.Feed = &d.FilterFeeds[i]
					d.Filter.Feed = id
					d.FeedFiltered = true
					keep.Set("feed", id)
					if !weather {
						pq.Weather = store.WeatherAny // one feed: show everything on it
					}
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
		if weather {
			if v := tagValue(r.URL.Query().Get("condition")); v != "" {
				pq.Condition, d.Filter.Condition = v, v
				keep.Set("condition", v)
			}
			if v := tagValue(r.URL.Query().Get("daypart")); v != "" {
				pq.Daypart, d.Filter.Daypart = v, v
				keep.Set("daypart", v)
			}
			d.Conditions, d.Dayparts, _ = s.Store.WeatherTagCounts(ctx)
			if weather {
				keep.Set("library", "weather")
			}
		}
		d.Filter.Active = len(keep) > 0 && !(len(keep) == 1 && weather)
		if !weather {
			d.ShowLabels = true
			if v := strings.TrimSpace(r.URL.Query().Get("label")); v != "" {
				if v == "none" {
					pq.Label, d.Filter.Label = -1, v
					keep.Set("label", v)
				} else if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
					pq.Label, d.Filter.Label = n, v
					keep.Set("label", v)
				}
			}
			labels, _ := s.Store.ListPhotoLabels(ctx)
			now := time.Now()
			for _, l := range labels {
				d.Labels = append(d.Labels, labelAdminRow{ID: l.ID, Name: l.Name, BirthDate: l.BirthDate, ShowOnFrame: l.ShowOnFrame, Photos: l.Photos, Example: store.LabelAgeText(l.Name, l.BirthDate, now, s.loc)})
				d.LabelChoices = append(d.LabelChoices, labelChoice{ID: l.ID, Name: l.Name, Selected: d.Filter.Label == strconv.FormatInt(l.ID, 10)})
			}
		}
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
		tags, _ := s.Store.AllPhotoTags(ctx)
		metas, _ := s.Store.AllPhotoMeta(ctx)
		for i, p := range list {
			row := photoRow{
				ID: p.ID, Sender: p.Sender, Group: p.GroupName, Caption: p.Caption, Source: p.Source, Hidden: p.Hidden,
				When: p.TakenAt.In(s.loc).Format("2 Jan 2006 3:04 PM"), Sources: srcCount[p.ID], Possible: p.DupState == "possible",
			}
			if t, ok := tags[p.ID]; ok && (t[0] != "" || t[1] != "") {
				row.Weather = true
				row.Tags = strings.ReplaceAll(strings.Trim(t[0]+" · "+t[1], " ·"), "_", " ")
				row.Condition, row.Daypart = t[0], t[1]
			}
			if mt, ok := metas[p.ID]; ok {
				row.Forwarded = mt.Forwarded
				row.FrameCaption = mt.FrameCaption(s.loc)
				row.ShownSender = mt.EffectiveSender()
				if mt.Label != nil {
					row.LabelText = store.LabelAgeText(mt.Label.Name, mt.Label.BirthDate, mt.TakenAt, s.loc)
				}
				row.Caption = mt.EffectiveDescription()
				row.Sender = mt.EffectiveSender()
			}
			if t, ok := tags[p.ID]; ok && (t[0] != "" || t[1] != "") {
				row.CondChoices = tagChoices(weatherConditions, t[0])
				row.DayChoices = tagChoices(weatherDayparts, t[1])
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

func (s *Server) adminUploadPage(w http.ResponseWriter, r *http.Request) {
	d := s.base(r, "upload", "Upload", "Add photos by hand, for example from your phone or by dragging them from Photos. They are rendered for the feed exactly like WhatsApp photos.")
	feeds, _ := s.Store.Feeds(r.Context())
	want := r.URL.Query().Get("feed")
	locked := ""
	for _, f := range feeds {
		if f.ID == want {
			locked = f.ID
		}
	}
	for _, f := range feeds {
		p := pick{Value: f.ID, Label: f.Name}
		switch {
		case locked != "":
			p.Checked = f.ID == locked
		case len(feeds) == 1:
			p.Checked = true // the only feed: nothing to get wrong
		}
		if f.IncludeUploads {
			p.Detail = "Shows manual uploads"
		}
		d.UploadFeeds = append(d.UploadFeeds, p)
	}
	if locked != "" {
		d.UploadLocked = true
		for _, f := range feeds {
			if f.ID == locked {
				d.UploadLockedName = f.Name
			}
		}
	}
	d.UploadConditions, d.UploadDayparts = weatherConditions, weatherDayparts
	s.render(w, "upload.html", "layout", d)
}

func (s *Server) adminSettingsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := s.base(r, "settings", "Feed settings", "When the screen sleeps, how fast the slideshow advances, and which WhatsApp photos are kept. These apply to every feed.")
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
