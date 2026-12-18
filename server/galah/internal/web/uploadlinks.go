package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mjoconr/galah/internal/photos"
	"github.com/mjoconr/galah/internal/store"
)

// Phone upload links: /u/<token> is a public, upload-only page for one feed, meant for
// an iPhone (Safari "Add to Home Screen") or an Apple Shortcut. The token is the only
// credential. A link can add photos to its own feed and nothing else: it never lists,
// shows or deletes photos, and gives no access to /admin or other feeds.
//
//	GET  /u/{token}                 the mobile upload page
//	POST /u/{token}                 add photo(s): multipart field photo, file or photos;
//	                                or one raw image body (image/*)
//	GET  /u/{token}/manifest.webmanifest   web app manifest for Add to Home Screen
//	GET  /u/assets/{file}           phone.css, phone.js, icon-180.png, icon-512.png

const (
	maxLinkFileBytes    = 32 << 20 // per photo, same order as a large iPhone original
	maxLinkRequestBytes = 60 << 20 // whole request, as for /admin/upload
	maxLinkFiles        = 60       // photos in one no-JS form post
	maxLinkTextRunes    = 300
)

// ---- rate limiting ----

// tokenBucket allows a burst, then refills at a steady rate.
type tokenBucket struct {
	tokens float64
	last   time.Time
}

type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*tokenBucket
	burst   float64
	perSec  float64
	swept   time.Time
}

func newRateLimiter(burst float64, per time.Duration) *rateLimiter {
	return &rateLimiter{buckets: map[string]*tokenBucket{}, burst: burst, perSec: 1 / per.Seconds()}
}

// peek reports whether key still has a token, without spending one.
func (l *rateLimiter) peek(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[key]
	if b == nil {
		return true, 0
	}
	t := math.Min(l.burst, b.tokens+math.Max(0, now.Sub(b.last).Seconds())*l.perSec)
	if t >= 1 {
		return true, 0
	}
	return false, time.Duration((1-t)/l.perSec*float64(time.Second)) + time.Second
}

// allow spends n tokens for key; when it cannot, it says how long until it could.
func (l *rateLimiter) allow(key string, n float64, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.swept) > 10*time.Minute {
		for k, b := range l.buckets {
			if now.Sub(b.last) > 30*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b := l.buckets[key]
	if b == nil {
		b = &tokenBucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	if d := now.Sub(b.last).Seconds(); d > 0 {
		b.tokens = math.Min(l.burst, b.tokens+d*l.perSec)
		b.last = now
	}
	if b.tokens >= n {
		b.tokens -= n
		return true, 0
	}
	return false, time.Duration((n-b.tokens)/l.perSec*float64(time.Second)) + time.Second
}

// linkLimits: a batch of 30 holiday photos goes straight through on one link, then
// uploads settle to about 20 a minute. Page loads and failed token guesses are limited
// per client address.
type linkLimits struct {
	uploadLink *rateLimiter // POST per link
	uploadIP   *rateLimiter // POST per client address
	pageIP     *rateLimiter // GET per client address
	missIP     *rateLimiter // unknown/revoked tokens per client address
}

func newLinkLimits() *linkLimits {
	return &linkLimits{
		uploadLink: newRateLimiter(40, 3*time.Second),
		uploadIP:   newRateLimiter(80, 2*time.Second),
		pageIP:     newRateLimiter(60, time.Second),
		missIP:     newRateLimiter(20, 6*time.Second),
	}
}

// clientIP is the caller's address. Behind Caddy (a loopback peer) it is the last
// X-Forwarded-For entry, which Caddy appends itself; anything a client sent before it is
// ignored. Direct callers are known by their peer address.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); net.ParseIP(last) != nil {
				return last
			}
		}
	}
	return host
}

// ---- headers ----

func linkHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("Content-Security-Policy",
		"default-src 'none'; img-src 'self' data: blob:; style-src 'self'; script-src 'self'; connect-src 'self'; manifest-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
}

func (s *Server) limits() *linkLimits {
	s.linkOnce.Do(func() { s.linkLimits = newLinkLimits() })
	return s.linkLimits
}

func (s *Server) linkNotFound(w http.ResponseWriter, r *http.Request, jsonOut bool) {
	if jsonOut {
		writeJSON(w, http.StatusNotFound, linkResult{OK: false, Error: "not found", Message: "This upload link does not work any more."})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_ = phoneNotFoundTpl.Execute(w, nil)
}

func (s *Server) linkTooMany(w http.ResponseWriter, wait time.Duration, jsonOut bool) {
	secs := int(math.Ceil(wait.Seconds()))
	w.Header().Set("Retry-After", fmt.Sprint(secs))
	msg := "Too many uploads just now. Please wait a minute and try again."
	if jsonOut {
		writeJSON(w, http.StatusTooManyRequests, linkResult{OK: false, Error: "rate limited", Message: msg})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusTooManyRequests)
	_ = phoneBusyTpl.Execute(w, msg)
}

// wantsLinkJSON: Shortcuts and the page script ask for JSON.
func wantsLinkJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json") || r.URL.Query().Get("format") == "json" ||
		r.Header.Get("X-Requested-With") != ""
}

// lookupLink checks the token, counting misses per address so guessing is slow.
func (s *Server) lookupLink(w http.ResponseWriter, r *http.Request, jsonOut bool) (store.UploadLink, store.Feed, bool) {
	ip := clientIP(r)
	now := time.Now()
	if ok, wait := s.limits().missIP.peek(ip, now); !ok {
		s.linkTooMany(w, wait, jsonOut)
		return store.UploadLink{}, store.Feed{}, false
	}
	l, ok := s.Store.UploadLinkByToken(r.Context(), r.PathValue("token"))
	var f store.Feed
	if ok {
		f, ok, _ = s.Store.Feed(r.Context(), l.FeedID)
	}
	if !ok {
		if allowed, wait := s.limits().missIP.allow(ip, 1, now); !allowed {
			s.linkTooMany(w, wait, jsonOut)
			return l, f, false
		}
		s.linkNotFound(w, r, jsonOut)
		return l, f, false
	}
	return l, f, true
}

// ---- GET page ----

type phonePage struct {
	FeedName      string
	Action        string
	Manifest      string
	DefaultSender string
	Msg           string
	MsgBad        bool
	Ver           string
}

func (s *Server) phoneUploadPage(w http.ResponseWriter, r *http.Request) {
	linkHeaders(w)
	if ok, wait := s.limits().pageIP.allow(clientIP(r), 1, time.Now()); !ok {
		s.linkTooMany(w, wait, false)
		return
	}
	l, f, ok := s.lookupLink(w, r, false)
	if !ok {
		return
	}
	msg := r.URL.Query().Get("msg")
	if len(msg) > 400 {
		msg = msg[:400]
	}
	d := phonePage{FeedName: f.Name, Action: "/u/" + l.Token, Manifest: "/u/m/" + l.Token,
		DefaultSender: l.DefaultSender, Msg: msg, MsgBad: strings.HasPrefix(msg, "Problem") || strings.HasPrefix(msg, "Nothing"), Ver: s.ver}
	var buf bytes.Buffer
	if err := phoneTpl.Execute(&buf, d); err != nil {
		s.Logf("phone upload template: %v", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

func (s *Server) phoneManifest(w http.ResponseWriter, r *http.Request) {
	linkHeaders(w)
	l, f, ok := s.lookupLink(w, r, false)
	if !ok {
		return
	}
	m := map[string]any{
		"name":             "Add photos to " + f.Name,
		"short_name":       "Add photos",
		"start_url":        "/u/" + l.Token,
		"scope":            "/u/" + l.Token,
		"display":          "standalone",
		"background_color": "#fbf6ee",
		"theme_color":      "#2f6b45",
		"icons": []map[string]string{
			{"src": "/u/assets/icon-180.png", "sizes": "180x180", "type": "image/png"},
			{"src": "/u/assets/icon-512.png", "sizes": "512x512", "type": "image/png"},
		},
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	_ = json.NewEncoder(w).Encode(m)
}

// ---- POST ----

// linkResult is the JSON reply to a link upload.
type linkResult struct {
	OK         bool     `json:"ok"`
	Added      int      `json:"added"`
	Duplicates int      `json:"duplicates"`
	Feed       string   `json:"feed,omitempty"`
	Message    string   `json:"message"`
	Errors     []string `json:"errors,omitempty"`
	Error      string   `json:"error,omitempty"`
}

type linkFile struct {
	name string
	data []byte
	err  error
}

func clip(v string, n int) string {
	v = strings.Join(strings.Fields(v), " ")
	if utf8.RuneCountInString(v) > n {
		v = string([]rune(v)[:n])
	}
	return v
}

func (s *Server) phoneUploadPost(w http.ResponseWriter, r *http.Request) {
	linkHeaders(w)
	jsonOut := wantsLinkJSON(r)
	ip := clientIP(r)
	now := time.Now()
	if ok, wait := s.limits().uploadIP.allow(ip, 1, now); !ok {
		s.linkTooMany(w, wait, jsonOut)
		return
	}
	l, f, ok := s.lookupLink(w, r, jsonOut)
	if !ok {
		return
	}
	if ok, wait := s.limits().uploadLink.allow(l.ID, 1, now); !ok {
		s.linkTooMany(w, wait, jsonOut)
		return
	}
	back := "/u/" + l.Token
	fail := func(code int, msg string) {
		if jsonOut {
			writeJSON(w, code, linkResult{OK: false, Feed: f.Name, Error: msg, Message: msg})
			return
		}
		if code == http.StatusRequestEntityTooLarge {
			redirectTo(w, r, back, "Nothing added. Problem: that photo is too large (limit 32 MB).", "")
			return
		}
		redirectTo(w, r, back, "Nothing added. Problem: "+msg, "")
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxLinkRequestBytes)
	ctype, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var files []linkFile
	var sender, caption string
	switch {
	case strings.HasPrefix(ctype, "multipart/"):
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				fail(http.StatusRequestEntityTooLarge, "too large")
				return
			}
			fail(http.StatusBadRequest, "the upload could not be read")
			return
		}
		defer r.MultipartForm.RemoveAll()
		sender, caption = r.FormValue("sender"), r.FormValue("caption")
		var fhs []*multipart.FileHeader
		for _, field := range []string{"photo", "file", "photos"} {
			fhs = append(fhs, r.MultipartForm.File[field]...)
		}
		if len(fhs) == 0 { // any file part, whatever the shortcut called it
			for _, list := range r.MultipartForm.File {
				fhs = append(fhs, list...)
			}
		}
		if len(fhs) > maxLinkFiles {
			fail(http.StatusBadRequest, fmt.Sprintf("please add at most %d photos at a time", maxLinkFiles))
			return
		}
		for _, fh := range fhs {
			lf := linkFile{name: fh.Filename}
			if fh.Size > maxLinkFileBytes {
				lf.err = errors.New("too large (limit 32 MB)")
			} else if in, err := fh.Open(); err != nil {
				lf.err = err
			} else {
				lf.data, lf.err = readAllLimit(in, maxLinkFileBytes)
				in.Close()
				if lf.err != nil && lf.err.Error() == "file too large" {
					lf.err = errors.New("too large (limit 32 MB)")
				}
			}
			files = append(files, lf)
		}
	case strings.HasPrefix(ctype, "image/") || ctype == "application/octet-stream" || ctype == "":
		// One raw image body (some clients POST the file itself).
		sender, caption = r.URL.Query().Get("sender"), r.URL.Query().Get("caption")
		data, err := readAllLimit(r.Body, maxLinkFileBytes)
		var mbe *http.MaxBytesError
		switch {
		case errors.As(err, &mbe) || (err != nil && err.Error() == "file too large"):
			fail(http.StatusRequestEntityTooLarge, "too large")
			return
		case err != nil:
			fail(http.StatusBadRequest, "the upload could not be read")
			return
		}
		files = append(files, linkFile{name: "photo", data: data})
	default:
		fail(http.StatusUnsupportedMediaType, "send the photo as multipart/form-data (field file)")
		return
	}
	if len(files) == 0 {
		fail(http.StatusBadRequest, "choose a photo first")
		return
	}
	sender, caption = clip(sender, 80), clip(caption, maxLinkTextRunes)
	if sender == "" {
		sender = l.DefaultSender
	}

	feeds, _ := s.Store.Feeds(r.Context())
	var added, dups int
	var errs []string
	for _, lf := range files {
		if lf.err != nil {
			errs = append(errs, lf.name+": "+lf.err.Error())
			continue
		}
		o, err := s.Ingest.IngestOutcome(r.Context(), lf.data, photos.Meta{Source: "upload", Sender: sender, Caption: caption, TakenAt: time.Now()})
		id, dup := "", false
		switch {
		case err == nil && o.Status != photos.StatusKnown:
			added++
			id = o.Photo.ID
		case err == nil || errors.Is(err, store.ErrDuplicate):
			dups++
			dup = true
			id = o.Existing
		}
		if id != "" {
			for _, fd := range feeds {
				if fd.ID == f.ID {
					if err := s.Store.SetFeedShown(r.Context(), fd.ID, id, true); err != nil {
						errs = append(errs, lf.name+": "+err.Error())
					}
					continue
				}
				if dup {
					continue // already held: leave where it is shown alone
				}
				// A new upload must not appear on other feeds that show manual uploads.
				if err := s.Store.SetFeedShown(r.Context(), fd.ID, id, false); err != nil {
					errs = append(errs, lf.name+": "+err.Error())
				}
			}
		}
		if err != nil && !errors.Is(err, store.ErrDuplicate) {
			errs = append(errs, lf.name+": "+linkProblem(err))
		}
	}
	if added+dups > 0 {
		_ = s.Store.TouchUploadLink(r.Context(), l.ID)
	}
	n := added + dups
	msg := fmt.Sprintf("Added %d photo%s to %s.", added, plural(added), f.Name)
	if dups > 0 {
		msg = fmt.Sprintf("Added %d photo%s to %s. %d %s already there.", added, plural(added), f.Name, dups, wasWere(dups))
	}
	if len(errs) > 0 {
		msg += " Problems: " + strings.Join(errs, "; ")
	}
	code := http.StatusOK
	if n == 0 {
		code = http.StatusBadRequest
		if jsonOut {
			writeJSON(w, code, linkResult{OK: false, Feed: f.Name, Message: msg, Errors: errs, Error: "no photo added"})
			return
		}
		redirectTo(w, r, back, "Nothing added. Problem: "+strings.Join(errs, "; "), "")
		return
	}
	if jsonOut {
		writeJSON(w, code, linkResult{OK: true, Added: added, Duplicates: dups, Feed: f.Name, Message: msg, Errors: errs})
		return
	}
	redirectTo(w, r, back, msg, "")
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func wasWere(n int) string {
	if n == 1 {
		return "was"
	}
	return "were"
}

func linkProblem(err error) string {
	if errors.Is(err, photos.ErrUnsupported) {
		return "not a photo galah can read (use JPEG, PNG, HEIC or WebP)"
	}
	return "could not be read as a photo"
}

// ---- assets ----

var (
	phoneOnce sync.Once
	icon180   []byte
	icon512   []byte
)

func (s *Server) phoneAsset(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	name := r.PathValue("file")
	var ctype string
	var body []byte
	switch name {
	case "phone.css":
		ctype, body = "text/css; charset=utf-8", []byte(phoneCSS)
	case "phone.js":
		ctype, body = "text/javascript; charset=utf-8", []byte(phoneJS)
	case "icon-180.png", "icon-512.png":
		phoneOnce.Do(func() { icon180, icon512 = drawIcon(180), drawIcon(512) })
		ctype = "image/png"
		body = icon180
		if name == "icon-512.png" {
			body = icon512
		}
	default:
		s.notFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ctype)
	if r.URL.Query().Get("v") == s.ver {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	_, _ = w.Write(body)
}

// drawIcon draws the home-screen icon: a warm photo card with a plus sign.
func drawIcon(size int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	f := float64(size)
	bg := color.RGBA{0x2f, 0x6b, 0x45, 0xff}
	card := color.RGBA{0xfb, 0xf6, 0xee, 0xff}
	sun := color.RGBA{0xe8, 0xa3, 0x3d, 0xff}
	hill := color.RGBA{0x7f, 0xb0, 0x8a, 0xff}
	plus := color.RGBA{0xc0, 0x4a, 0x3a, 0xff}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			img.Set(x, y, bg)
		}
	}
	in := func(v, lo, hi float64) bool { return v >= lo*f && v < hi*f }
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			fx, fy := float64(x), float64(y)
			if in(fx, 0.14, 0.86) && in(fy, 0.16, 0.78) {
				c := card
				dx, dy := fx/f-0.66, fy/f-0.32
				if dx*dx+dy*dy < 0.07*0.07 {
					c = sun
				}
				if fy/f > 0.62-0.25*math.Abs(math.Sin((fx/f)*4)) && fy/f > 0.45 {
					c = hill
				}
				img.Set(x, y, c)
			}
			// plus badge bottom right
			cx, cy, rr := 0.76*f, 0.74*f, 0.19*f
			if (fx-cx)*(fx-cx)+(fy-cy)*(fy-cy) < rr*rr {
				img.Set(x, y, card)
				if (math.Abs(fx-cx) < 0.035*f && math.Abs(fy-cy) < 0.12*f) || (math.Abs(fy-cy) < 0.035*f && math.Abs(fx-cx) < 0.12*f) {
					img.Set(x, y, plus)
				}
			}
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}
