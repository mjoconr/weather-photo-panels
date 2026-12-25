package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mjoconr/galah/internal/store"
)

// Pairing a panel with its own token (phone-scan flow).
//
//	POST /api/v1/pair/request  {"device","board"}             no token. Opens a 10-minute request;
//	     returns {"request_id","poll_secret","user_code","approve_path","approve_url","expires_in"}.
//	     The panel shows approve_url as a QR code (and user_code as text).
//	POST /api/v1/pair/poll     {"request_id","poll_secret"}   {"status":"pending"} while waiting,
//	     {"status":"approved","token","feed_id","feed_name"} once, then "rejected" or "expired".
//	GET  /admin/pair[?code=]   pending requests (approve/reject) and paired panels (revoke).
//
// pathPanels is the Panels page. /admin/pair is its old address: pairing QR codes made
// by deployed firmware point at /admin/pair?code=..., so it still works (GET redirects).
const (
	pathPanels = "/admin/panels"
	pathPair   = "/admin/pair"
)

const maxPairBody = 4 << 10

type pairRequestBody struct {
	Device string `json:"device"`
	Board  string `json:"board"`
}

type pairPollBody struct {
	RequestID  string `json:"request_id"`
	PollSecret string `json:"poll_secret"`
}

// PairStartResponse is the body of POST /api/v1/pair/request.
type PairStartResponse struct {
	RequestID   string `json:"request_id"`
	PollSecret  string `json:"poll_secret"`
	UserCode    string `json:"user_code"`
	ApprovePath string `json:"approve_path"`
	ApproveURL  string `json:"approve_url"`
	ExpiresIn   int    `json:"expires_in"`
}

// PairPollResponse is the body of POST /api/v1/pair/poll.
type PairPollResponse struct {
	Status string `json:"status"`
	Token  string `json:"token,omitempty"`
	// frame_id / frame_name are the names deployed panel firmware reads; feed_id /
	// feed_name carry the same values under the new name.
	FrameID   string `json:"frame_id,omitempty"`
	FrameName string `json:"frame_name,omitempty"`
	FeedID    string `json:"feed_id,omitempty"`
	FeedName  string `json:"feed_name,omitempty"`
}

func readJSONBody(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxPairBody))
	return dec.Decode(v)
}

func noStore(w http.ResponseWriter) { w.Header().Set("Cache-Control", "no-store") }

func (s *Server) apiPairRequest(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	var b pairRequestBody
	if err := readJSONBody(r, &b); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json"})
		return
	}
	device := strings.ToLower(strings.TrimSpace(b.Device))
	if device == "" || !deviceRe.MatchString(device) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "device is required"})
		return
	}
	if _, ok := boardChip(b.Board); !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown board"})
		return
	}
	p, err := s.Store.StartPairing(r.Context(), device, b.Board)
	if errors.Is(err, store.ErrTooManyPairs) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		s.Logf("pair request: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	path := pathPanels + "?" + url.Values{"code": {p.UserCode}}.Encode()
	writeJSON(w, http.StatusOK, PairStartResponse{RequestID: p.ID, PollSecret: p.PollSecret, UserCode: p.UserCode,
		ApprovePath: path, ApproveURL: s.baseURL(r) + path, ExpiresIn: int(store.PairTTL / time.Second)})
}

func (s *Server) apiPairPoll(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	var b pairPollBody
	if err := readJSONBody(r, &b); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json"})
		return
	}
	res, err := s.Store.PollPairing(r.Context(), b.RequestID, b.PollSecret)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, PairPollResponse{Status: "unknown"})
		return
	}
	if err != nil {
		s.Logf("pair poll: %v", err) // never logs the token
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	writeJSON(w, http.StatusOK, PairPollResponse{Status: res.Status, Token: res.Token,
		FrameID: res.FeedID, FrameName: res.FeedName, FeedID: res.FeedID, FeedName: res.FeedName})
}

func (s *Server) baseURL(r *http.Request) string {
	return strings.TrimSuffix(s.apiURL(r), "/api/v1/photos.json")
}

// ---- admin ----

type pendingPairRow struct {
	ID, Code, Device, Board, BoardLabel, Expires string
	Match                                        bool // the code the admin arrived with
}

type panelTokenRow struct {
	ID, Label, Device, Board, BoardLabel, FeedID, Feed, Created, LastSeen, Revoked string
	Active                                                                         bool
	Feeds                                                                          []feedChoice
}

type feedChoice struct {
	Value, Label string
	Selected     bool
}

type pairingPage struct {
	Code     string
	NoMatch  bool
	Pending  []pendingPairRow
	Panels   []panelTokenRow
	Feeds    []pick
	HasCodes bool
}

func boardLabel(id string) string {
	for _, b := range FirmwareBoards {
		if b.ID == id {
			return b.Label
		}
	}
	return id
}

func (s *Server) adminPairPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := s.base(r, "pair", "Panels", "Pair a panel with its own token: the panel shows a QR code, scan it with your phone, then approve it here. Feeds' shared tokens keep working until every panel is paired.")
	pp := &pairingPage{Code: store.NormalizeUserCode(r.URL.Query().Get("code"))}
	feeds, _ := s.Store.Feeds(ctx)
	names := map[string]string{}
	for _, f := range feeds {
		names[f.ID] = f.Name
		pp.Feeds = append(pp.Feeds, pick{Value: f.ID, Label: f.Name})
	}
	pending, err := s.Store.PendingPairs(ctx)
	if err != nil {
		s.Logf("pair page: %v", err)
	}
	now := time.Now()
	for _, p := range pending {
		row := pendingPairRow{ID: p.ID, Code: p.UserCode, Device: p.DeviceID, Board: p.Board, BoardLabel: boardLabel(p.Board),
			Match: pp.Code != "" && p.UserCode == pp.Code}
		mins := int(p.ExpiresAt.Sub(now).Round(time.Minute) / time.Minute)
		row.Expires = "expires in under a minute"
		if mins >= 1 {
			row.Expires = "expires in " + strconv.Itoa(mins) + " min"
		}
		if pp.Code != "" && !row.Match {
			continue // arrived from a QR code: show only that panel
		}
		pp.Pending = append(pp.Pending, row)
	}
	pp.NoMatch = pp.Code != "" && len(pp.Pending) == 0
	toks, err := s.Store.PanelTokens(ctx)
	if err != nil {
		s.Logf("pair page tokens: %v", err)
	}
	when := func(t time.Time, zero string) string {
		if t.IsZero() {
			return zero
		}
		return t.In(s.loc).Format("2 Jan 2006 3:04 PM")
	}
	for _, t := range toks {
		feed := names[t.FeedID]
		if feed == "" {
			feed = "(deleted feed)"
		}
		row := panelTokenRow{ID: t.ID, Label: t.Label, Device: t.DeviceID, Board: t.Board, BoardLabel: boardLabel(t.Board),
			FeedID: t.FeedID, Feed: feed, Created: when(t.CreatedAt, ""), LastSeen: when(t.LastSeenAt, "never"),
			Revoked: when(t.RevokedAt, ""), Active: t.Active()}
		if t.Active() {
			for _, f := range feeds {
				row.Feeds = append(row.Feeds, feedChoice{Value: f.ID, Label: f.Name, Selected: f.ID == t.FeedID})
			}
		}
		pp.Panels = append(pp.Panels, row)
	}
	d.Pairing = pp
	s.render(w, "pairing.html", "layout", d)
}

func (s *Server) adminPairApprove(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	err := s.Store.ApprovePairing(r.Context(), r.PostForm.Get("id"), formFeed(r.PostForm), r.PostForm.Get("label"))
	if err != nil {
		redirectTo(w, r, pathPanels, "Not approved: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathPanels, "Approved. The panel picks up its token within a few seconds.", "")
}

func (s *Server) adminPairReject(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if err := s.Store.RejectPairing(r.Context(), r.PostForm.Get("id")); err != nil {
		redirectTo(w, r, pathPanels, "Not rejected: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathPanels, "Rejected.", "")
}

// adminPairFeed moves an active paired panel to another feed.
func (s *Server) adminPairFeed(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	t, err := s.Store.MovePanelToken(r.Context(), r.PostForm.Get("id"), formFeedID(r.PostForm))
	if err != nil {
		redirectTo(w, r, pathPanels, "Not moved: "+err.Error(), "")
		return
	}
	name := t.Label
	if name == "" {
		name = t.DeviceID
	}
	feed := t.FeedID
	if f, ok, _ := s.Store.Feed(r.Context(), t.FeedID); ok {
		feed = f.Name
	}
	redirectTo(w, r, pathPanels, fmt.Sprintf("%s now shows %s.", name, feed), "")
}

func (s *Server) adminPairRevoke(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if err := s.Store.RevokePanelToken(r.Context(), r.PostForm.Get("id")); err != nil {
		redirectTo(w, r, pathPanels, "Not revoked: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathPanels, "Revoked. That panel's token stopped working.", "")
}

func (s *Server) adminPairDelete(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if err := s.Store.DeletePanelToken(r.Context(), r.PostForm.Get("id")); err != nil {
		redirectTo(w, r, pathPanels, "Not removed: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathPanels, "Removed.", "")
}

// formFeedID reads the chosen feed of the Switch feed form ("feed_id", or the old "frame_id").
func formFeedID(f url.Values) string {
	if v := f.Get("feed_id"); v != "" {
		return v
	}
	return f.Get("frame_id")
}

// adminPairRedirect sends the old Panels address (/admin/pair, used by pairing QR codes)
// to /admin/panels, keeping the query (the scanned code).
func (s *Server) adminPairRedirect(w http.ResponseWriter, r *http.Request) {
	to := pathPanels
	if r.URL.RawQuery != "" {
		to += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// adminPanelRename renames one paired panel (POST /admin/panels/{id}/rename).
func (s *Server) adminPanelRename(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	label := strings.TrimSpace(r.PostForm.Get("label"))
	switch err := s.Store.RenamePanel(r.Context(), r.PathValue("id"), label); {
	case errors.Is(err, store.ErrNotFound):
		redirectTo(w, r, pathPanels, "Not renamed: no such panel.", "")
	case err != nil:
		redirectTo(w, r, pathPanels, "Not renamed: "+err.Error(), "")
	default:
		redirectTo(w, r, pathPanels, "Panel renamed.", "")
	}
}
