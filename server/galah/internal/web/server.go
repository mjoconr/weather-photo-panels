// Package web serves galah's public feed API and the private /admin UI.
//
// Routing summary (Caddy gates /admin* by source IP; the app itself trusts nothing
// but defends /admin POSTs against cross-site requests):
//
//	GET  /                          404 text/plain
//	GET  /healthz                   health JSON: loopback callers, or bearer GALAH_HEALTH_TOKEN
//	GET  /livez                     {"ok":true}
//	GET  /api/v1/photos.json        bearer token required
//	GET  /api/v1/photos/{id}.jpg    bearer token required
//	GET  /api/v1/firmware/{board}/latest      bearer token; panel OTA manifest (firmware.go)
//	GET  /api/v1/firmware/{board}/{id}.bin    bearer token; panel OTA image
//	POST /api/v1/pair/request, /api/v1/pair/poll  no token; panel pairing (pairing.go)
//	     /admin ...                 server-rendered admin UI
package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mjoconr/galah/internal/photos"
	"github.com/mjoconr/galah/internal/store"
	"github.com/mjoconr/galah/internal/whatsapp"
	_ "time/tzdata" // Australia/Adelaide even on minimal images
)

//go:embed templates/*.html
var tplFS embed.FS

// WhatsApp is the subset of whatsapp.Service the admin UI drives.
type WhatsApp interface {
	Status() whatsapp.Status
	CurrentQRPNG() ([]byte, bool)
	StartPairing(ctx context.Context) error
	Accounts(ctx context.Context) ([]whatsapp.AccountStatus, error)
	SetAccountEnabled(ctx context.Context, account string, enabled bool) error
	Unlink(ctx context.Context, account string) error
	ListJoinedGroups(ctx context.Context) ([]whatsapp.Group, error)
	KickBackfill() // process pending history photos of ticked groups in the background
}

// skippedRetrier is implemented by *whatsapp.Service: manual retry of not-downloaded media.
type skippedRetrier interface {
	RetrySkipped(ctx context.Context, ids []string) whatsapp.RetryResult
}

// forwardedRecoverer is implemented by *whatsapp.Service: re-queue a group's skipped
// forwarded media after "include forwarded" is switched on.
type forwardedRecoverer interface {
	RecoverForwarded(ctx context.Context, chat string) (images, videos int)
}

// Server wires the HTTP handlers.
type Server struct {
	Store    *store.Store
	Ingest   *photos.Ingestor
	WA       WhatsApp // may be nil (WhatsApp disabled)
	Timezone string   // reported to the feed, default Australia/Adelaide
	Logf     func(format string, args ...any)

	tpl map[string]*template.Template
	ver string // asset version
	loc *time.Location

	HealthToken string    // GALAH_HEALTH_TOKEN: lets non-loopback callers read /healthz
	Version     string    // build version, reported by /healthz
	Started     time.Time // process start, for uptime
	DataDir     string    // whose filesystem's free space /healthz reports

	linkOnce   sync.Once // phone upload link rate limiters, made on first use
	linkLimits *linkLimits
}

const (
	maxUploadBytes = 60 << 20
	defaultLimit   = 200
	maxLimit       = 1000
)

var idRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

// New validates configuration and parses templates.
func New(s *Server) (*Server, error) {
	if s.Timezone == "" {
		s.Timezone = "Australia/Adelaide"
	}
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil {
		return nil, err
	}
	s.loc = loc
	if s.Logf == nil {
		s.Logf = func(string, ...any) {}
	}
	if s.tpl, err = parseTemplates(); err != nil {
		return nil, err
	}
	s.ver = assetVersion()
	return s, nil
}

// Handler returns the root handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.notFound)
	mux.HandleFunc("GET /favicon.ico", s.favicon)
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /livez", s.livez)

	mux.HandleFunc("GET /api/v1/photos.json", s.requireToken(s.apiPhotos))
	mux.HandleFunc("GET /api/v1/photos/{file}", s.requireToken(s.apiPhotoFile))
	mux.HandleFunc("GET /api/v1/firmware/{board}/latest", s.requireToken(s.apiFirmwareLatest))
	mux.HandleFunc("GET /api/v1/firmware/{board}/{file}", s.requireToken(s.apiFirmwareFile))
	mux.HandleFunc("POST /api/v1/pair/request", s.apiPairRequest)
	mux.HandleFunc("POST /api/v1/pair/poll", s.apiPairPoll)

	mux.HandleFunc("GET /u/assets/{file}", s.phoneAsset)
	mux.HandleFunc("GET /u/{token}", s.phoneUploadPage)
	mux.HandleFunc("POST /u/{token}", s.phoneUploadPost)
	mux.HandleFunc("GET /u/m/{token}", s.phoneManifest)
	mux.HandleFunc("/u/{rest...}", s.phoneUnknown)

	mux.HandleFunc("GET /admin", s.admin(s.adminIndex))
	mux.HandleFunc("GET /admin/{$}", s.admin(s.adminIndex))
	mux.HandleFunc("GET /admin/static/{file}", s.static)
	mux.HandleFunc("GET "+pathPhotos, s.admin(s.adminPhotos(false)))
	mux.HandleFunc("GET "+pathHidden, s.admin(s.adminPhotos(true)))
	mux.HandleFunc("GET "+pathWeather, s.admin(s.adminWeather))
	mux.HandleFunc("POST "+pathWeather+"/tags", s.admin(s.adminWeatherTags))
	mux.HandleFunc("GET /admin/frames", s.admin(s.redirectOldFrames))
	mux.HandleFunc("GET /admin/frames/{rest...}", s.admin(s.redirectOldFrames))
	mux.HandleFunc("GET "+pathFeeds, s.admin(s.adminFeedsPage))
	mux.HandleFunc("GET "+pathFeeds+"/{id}", s.admin(s.adminFeedPage))
	mux.HandleFunc("GET "+pathDuplicates, s.admin(s.adminDuplicatesPage))
	mux.HandleFunc("GET "+pathFirmware, s.admin(s.adminFirmwarePage))
	mux.HandleFunc("POST "+pathFirmware, s.admin(s.adminFirmwareUpload))
	mux.HandleFunc("POST "+pathFirmware+"/{id}/promote", s.admin(s.adminFirmwarePromote))
	mux.HandleFunc("POST "+pathFirmware+"/{id}/delete", s.admin(s.adminFirmwareDelete))
	mux.HandleFunc("POST "+pathFirmware+"/panels/channel", s.admin(s.adminFirmwarePanelChannel))
	mux.HandleFunc("POST "+pathFirmware+"/panels/remove", s.admin(s.adminFirmwarePanelRemove))
	mux.HandleFunc("GET "+pathPanels, s.admin(s.adminPairPage))
	mux.HandleFunc("GET "+pathPair, s.admin(s.adminPairPage)) // old address, still in pairing QR codes
	mux.HandleFunc("POST "+pathPanels+"/{id}/rename", s.admin(s.adminPanelRename))
	mux.HandleFunc("POST "+pathPair+"/approve", s.admin(s.adminPairApprove))
	mux.HandleFunc("POST "+pathPanels+"/approve", s.admin(s.adminPairApprove))
	mux.HandleFunc("POST "+pathPair+"/reject", s.admin(s.adminPairReject))
	mux.HandleFunc("POST "+pathPanels+"/reject", s.admin(s.adminPairReject))
	mux.HandleFunc("POST "+pathPair+"/revoke", s.admin(s.adminPairRevoke))
	mux.HandleFunc("POST "+pathPanels+"/revoke", s.admin(s.adminPairRevoke))
	mux.HandleFunc("POST "+pathPair+"/feed", s.admin(s.adminPairFeed))
	mux.HandleFunc("POST "+pathPair+"/frame", s.admin(s.adminPairFeed)) // old name
	mux.HandleFunc("POST "+pathPanels+"/feed", s.admin(s.adminPairFeed))
	mux.HandleFunc("POST "+pathPair+"/delete", s.admin(s.adminPairDelete))
	mux.HandleFunc("POST "+pathPanels+"/delete", s.admin(s.adminPairDelete))
	mux.HandleFunc("GET /admin/photos/{id}/info", s.admin(s.adminPhotoInfo))
	mux.HandleFunc("GET /admin/photos/{id}/meta", s.admin(s.adminPhotoMeta))
	mux.HandleFunc("POST /admin/photos/{id}/meta", s.admin(s.adminPhotoMeta))
	mux.HandleFunc("POST /admin/labels", s.admin(s.adminLabelCreate))
	mux.HandleFunc("POST /admin/labels/{id}", s.admin(s.adminLabelUpdate))
	mux.HandleFunc("POST /admin/labels/{id}/delete", s.admin(s.adminLabelDelete))
	mux.HandleFunc("POST "+pathFeeds, s.admin(s.adminFeedCreate))
	mux.HandleFunc("POST "+pathFeeds+"/{id}/rename", s.admin(s.adminFeedRename))
	mux.HandleFunc("POST "+pathFeeds+"/{id}/rules", s.admin(s.adminFeedRules))
	mux.HandleFunc("POST "+pathFeeds+"/{id}/token", s.admin(s.adminFeedToken))
	mux.HandleFunc("POST "+pathFeeds+"/{id}/delete", s.admin(s.adminFeedDelete))
	mux.HandleFunc("POST "+pathFeeds+"/{id}/links", s.admin(s.adminLinkCreate))
	mux.HandleFunc("POST "+pathFeeds+"/{id}/links/{link}/panels", s.admin(s.adminLinkPanels))
	mux.HandleFunc("POST "+pathFeeds+"/{id}/links/{link}/rotate", s.admin(s.adminLinkRotate))
	mux.HandleFunc("POST "+pathFeeds+"/{id}/links/{link}/revoke", s.admin(s.adminLinkRevoke))
	mux.HandleFunc("POST "+pathFeeds+"/{id}/links/{link}/delete", s.admin(s.adminLinkDelete))
	mux.HandleFunc("POST /admin/photos/{id}/feeds", s.admin(s.adminPhotoFeeds))
	mux.HandleFunc("POST /admin/photos/{id}/frames", s.admin(s.adminPhotoFeeds)) // old name
	mux.HandleFunc("POST "+pathDuplicates+"/keep", s.admin(s.adminDupKeep))
	mux.HandleFunc("POST "+pathDuplicates+"/merge", s.admin(s.adminDupMerge))
	mux.HandleFunc("GET "+pathWhatsApp, s.admin(s.adminWhatsAppRedirect))
	mux.HandleFunc("GET "+pathAccounts, s.admin(s.adminAccountsPage))
	mux.HandleFunc("POST "+pathAccounts+"/rename", s.admin(s.adminAccountRename))
	mux.HandleFunc("POST "+pathAccounts+"/enable", s.admin(s.adminAccountEnable))
	mux.HandleFunc("POST "+pathAccounts+"/unlink", s.admin(s.adminAccountUnlink))
	mux.HandleFunc("GET "+pathGroups, s.admin(s.adminGroupsPage))
	mux.HandleFunc("GET "+pathSkipped, s.admin(s.adminSkippedPage))
	mux.HandleFunc("GET "+pathSkipped+"/export", s.admin(s.adminSkippedExport))
	mux.HandleFunc("POST "+pathSkipped+"/retry", s.admin(s.adminSkippedRetry))
	mux.HandleFunc("GET "+pathUpload, s.admin(s.adminUploadPage))
	mux.HandleFunc("GET "+pathSettings, s.admin(s.adminSettingsPage))
	mux.HandleFunc("GET /admin/thumbs/{file}", s.admin(s.adminThumb))
	mux.HandleFunc("GET /admin/photos/{file}", s.admin(s.adminPhoto))
	mux.HandleFunc("POST /admin/whatsapp/pair", s.admin(s.adminPair))
	mux.HandleFunc("POST /admin/groups", s.admin(s.adminGroups))
	mux.HandleFunc("POST /admin/settings", s.admin(s.adminSettings))
	mux.HandleFunc("POST /admin/token/regenerate", s.admin(s.adminRegenToken))
	mux.HandleFunc("POST /admin/upload", s.admin(s.adminUpload))
	mux.HandleFunc("POST /admin/photos/{id}/hide", s.admin(s.adminHide(true)))
	mux.HandleFunc("POST /admin/photos/{id}/restore", s.admin(s.adminHide(false)))
	return secure(mux)
}

func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		// "same-origin" (not "no-referrer"): under no-referrer browsers send
		// "Origin: null" on same-origin form POSTs, which the admin origin check
		// would refuse. same-origin still sends no referrer to other sites.
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	http.Error(w, "404 page not found", http.StatusNotFound)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// ---- feed API ----

// tokenEqual compares in constant time (hashing first so lengths never leak).
func tokenEqual(a, b string) bool {
	ha, hb := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// FrameConfig is the "feed" object of photos.json.
type FrameConfig struct {
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	SlideSeconds int    `json:"slide_seconds"`
	NightStart   string `json:"night_start"`
	NightEnd     string `json:"night_end"`
	Timezone     string `json:"timezone"`
}

// APIPhoto is one entry of photos.json.
type APIPhoto struct {
	ID      string `json:"id"`
	URL     string `json:"url"`
	Sender  string `json:"sender"`
	Caption string `json:"caption"`
	Group   string `json:"group"`
	TakenAt string `json:"taken_at"`
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
	// Optional labels set on manual uploads (7" weather photos).
	Condition string `json:"condition,omitempty"`
	Daypart   string `json:"daypart,omitempty"`
}

// APIResponse is the body of GET /api/v1/photos.json.
type APIResponse struct {
	Schema int         `json:"schema"`
	Frame  FrameConfig `json:"frame"` // wire name kept for deployed panels
	Photos []APIPhoto  `json:"photos"`
}

func (s *Server) frameConfig(ctx context.Context) FrameConfig {
	ns, _ := s.Store.Setting(ctx, store.SettingNightStart, "21:00")
	ne, _ := s.Store.Setting(ctx, store.SettingNightEnd, "06:00")
	return FrameConfig{Width: photos.FrameW, Height: photos.FrameH, SlideSeconds: s.Store.SlideSeconds(ctx),
		NightStart: ns, NightEnd: ne, Timezone: s.Timezone}
}

func (s *Server) apiPhotos(w http.ResponseWriter, r *http.Request, f store.Feed) {
	limit := defaultLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = min(n, maxLimit)
		}
	}
	list, err := s.Store.ListFeedPhotos(r.Context(), f, limit)
	if err != nil {
		s.Logf("api photos: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	resp := APIResponse{Schema: 1, Frame: s.frameConfig(r.Context()), Photos: make([]APIPhoto, 0, len(list))}
	tags, err := s.Store.AllPhotoTags(r.Context())
	if err != nil {
		s.Logf("api photos: tags: %v", err)
		tags = nil
	}
	metas, err := s.Store.AllPhotoMeta(r.Context())
	if err != nil {
		s.Logf("api photos: labels: %v", err)
		metas = nil
	}
	for _, p := range list {
		t := tags[p.ID]
		caption, sender := p.Caption, p.Sender
		if m, ok := metas[p.ID]; ok {
			caption, sender = m.FrameCaption(s.loc), m.EffectiveSender()
		}
		resp.Photos = append(resp.Photos, APIPhoto{
			Condition: t[0], Daypart: t[1],
			ID: p.ID, URL: "/api/v1/photos/" + p.ID + ".jpg", Sender: asciiPunct(sender), Caption: asciiPunct(caption),
			Group: asciiPunct(p.GroupName), TakenAt: p.TakenAt.UTC().Format(time.RFC3339), SHA256: p.SHA256, Bytes: p.Bytes,
		})
	}
	body, _ := json.Marshal(resp)
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(body)
}

func fileID(r *http.Request) (string, bool) {
	id, ok := strings.CutSuffix(r.PathValue("file"), ".jpg")
	return id, ok && idRe.MatchString(id)
}

func (s *Server) apiPhotoFile(w http.ResponseWriter, r *http.Request, f store.Feed) {
	id, ok := fileID(r)
	if !ok {
		s.notFound(w, r)
		return
	}
	p, err := s.Store.Photo(r.Context(), id)
	if err != nil || p.Hidden || !s.Store.PhotoInFeed(r.Context(), f, id) { // each feed sees only its own photos
		s.notFound(w, r)
		return
	}
	switch size := r.URL.Query().Get("size"); size {
	case "", "800x1280":
	case "1024x600": // landscape, for the 7" weather panel
		b, err := s.Ingest.Landscape(id, p.OrigExt)
		if err != nil {
			s.Logf("api photo landscape: %v", err)
			s.notFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		if p.SHA256 != "" {
			w.Header().Set("ETag", "\""+p.SHA256+"-1024x600\"")
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
		return
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported size"})
		return
	}
	s.serveJPEG(w, r, s.Ingest.RenderedPath(id), p.SHA256, "public, max-age=86400")
}

func (s *Server) serveJPEG(w http.ResponseWriter, r *http.Request, path, sha, cacheControl string) {
	f, err := os.Open(path)
	if err != nil {
		s.notFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		s.notFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", cacheControl)
	if sha != "" {
		w.Header().Set("ETag", `"`+sha+`"`)
	}
	http.ServeContent(w, r, "", fi.ModTime(), f)
}

// ---- admin ----

func (s *Server) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy",
			"default-src 'none'; img-src 'self' data: blob:; style-src 'self'; script-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		if r.Method == http.MethodPost && !sameOrigin(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// sameOrigin rejects browser-driven cross-site POSTs (the admin UI has no login and no
// CSRF token; Caddy's IP allowlist is the gate, so we must make sure a random web page
// can't drive it).
//
// Rules, in order:
//   - Sec-Fetch-Site, when the browser sends it, must be same-origin or none. Pages
//     cannot forge this header, so it is the strongest signal.
//   - A real Origin must name this host. Only the host is compared, never the scheme:
//     Caddy terminates TLS and forwards plain HTTP to 127.0.0.1:8080, so the browser's
//     Origin is https://... while the request itself arrives as HTTP.
//   - "Origin: null" is what browsers send on form POSTs from a page served with
//     Referrer-Policy: no-referrer, but a cross-site attacker can also produce it
//     (e.g. a sandboxed iframe or a form with referrerpolicy=no-referrer). With no
//     CSRF token to fall back on, null is accepted only when Sec-Fetch-Site says
//     same-origin/none, or the Referer names this host; otherwise it is refused.
//   - A missing Origin is accepted if the Referer, when present, names this host
//     (non-browser clients send neither).
func sameOrigin(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	switch site {
	case "", "same-origin", "none":
	default:
		return false
	}
	sameSite := site == "same-origin" || site == "none"
	switch o := r.Header.Get("Origin"); {
	case o == "":
		ref := r.Header.Get("Referer")
		return ref == "" || refererSameHost(r, ref)
	case o == "null":
		if sameSite {
			return true
		}
		ref := r.Header.Get("Referer")
		return ref != "" && refererSameHost(r, ref)
	default:
		u, err := url.Parse(o)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return false
		}
		return hostMatches(r, u.Host)
	}
}

func refererSameHost(r *http.Request, ref string) bool {
	u, err := url.Parse(ref)
	return err == nil && u.Host != "" && hostMatches(r, u.Host)
}

// hostMatches compares an Origin/Referer host with the host the browser asked for.
// Caddy's reverse_proxy passes the original Host header through unchanged, so r.Host is
// normally the public name. X-Forwarded-Host is only consulted when r.Host is a
// loopback address (i.e. the proxy rewrote Host to its upstream), because any client
// can send X-Forwarded-Host itself.
func hostMatches(r *http.Request, host string) bool {
	if strings.EqualFold(host, r.Host) {
		return true
	}
	if isLoopbackHost(r.Host) {
		fwd, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Host"), ",")
		if fwd = strings.TrimSpace(fwd); fwd != "" && strings.EqualFold(host, fwd) {
			return true
		}
	}
	return false
}

func isLoopbackHost(h string) bool {
	if hp, _, err := net.SplitHostPort(h); err == nil {
		h = hp
	}
	h = strings.Trim(h, "[]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) adminThumb(w http.ResponseWriter, r *http.Request) {
	id, ok := fileID(r)
	if !ok {
		s.notFound(w, r)
		return
	}
	s.serveJPEG(w, r, s.Ingest.ThumbPath(id), "", "private, max-age=3600")
}

func (s *Server) adminPhoto(w http.ResponseWriter, r *http.Request) {
	id, ok := fileID(r)
	if !ok {
		s.notFound(w, r)
		return
	}
	s.serveJPEG(w, r, s.Ingest.RenderedPath(id), "", "private, max-age=3600")
}
