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
//	     {"status":"approved","token","frame_id","frame_name"} once, then "rejected" or "expired".
//	GET  /admin/pair[?code=]   pending requests (approve/reject) and paired panels (revoke).
const pathPair = "/admin/pair"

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
	Status    string `json:"status"`
	Token     string `json:"token,omitempty"`
	FrameID   string `json:"frame_id,omitempty"`
	FrameName string `json:"frame_name,omitempty"`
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
	path := pathPair + "?" + url.Values{"code": {p.UserCode}}.Encode()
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
	writeJSON(w, http.StatusOK, PairPollResponse{Status: res.Status, Token: res.Token, FrameID: res.FrameID, FrameName: res.FrameName})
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
	ID, Label, Device, Board, FrameID, Frame, Created, LastSeen, Revoked string
	Active                                                               bool
	Frames                                                               []frameChoice
}

type frameChoice struct {
	Value, Label string
	Selected     bool
}

type pairingPage struct {
	Code     string
	NoMatch  bool
	Pending  []pendingPairRow
	Panels   []panelTokenRow
	Frames   []pick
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
	d := s.base(r, "pair", "Panels", "Pair a panel with its own token: the panel shows a QR code, scan it with your phone, then approve it here. Frames' shared tokens keep working until every panel is paired.")
	pp := &pairingPage{Code: store.NormalizeUserCode(r.URL.Query().Get("code"))}
	frames, _ := s.Store.Frames(ctx)
	names := map[string]string{}
	for _, f := range frames {
		names[f.ID] = f.Name
		pp.Frames = append(pp.Frames, pick{Value: f.ID, Label: f.Name})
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
		frame := names[t.FrameID]
		if frame == "" {
			frame = "(deleted frame)"
		}
		row := panelTokenRow{ID: t.ID, Label: t.Label, Device: t.DeviceID, Board: t.Board, FrameID: t.FrameID, Frame: frame,
			Created: when(t.CreatedAt, ""), LastSeen: when(t.LastSeenAt, "never"), Revoked: when(t.RevokedAt, ""), Active: t.Active()}
		if t.Active() {
			for _, f := range frames {
				row.Frames = append(row.Frames, frameChoice{Value: f.ID, Label: f.Name, Selected: f.ID == t.FrameID})
			}
		}
		pp.Panels = append(pp.Panels, row)
	}
	d.Pairing = pp
	s.render(w, "pairing.html", "layout", d)
}

func (s *Server) adminPairApprove(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	err := s.Store.ApprovePairing(r.Context(), r.PostForm.Get("id"), r.PostForm.Get("frame"), r.PostForm.Get("label"))
	if err != nil {
		redirectTo(w, r, pathPair, "Not approved: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathPair, "Approved. The panel picks up its token within a few seconds.", "")
}

func (s *Server) adminPairReject(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if err := s.Store.RejectPairing(r.Context(), r.PostForm.Get("id")); err != nil {
		redirectTo(w, r, pathPair, "Not rejected: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathPair, "Rejected.", "")
}

// adminPairFrame moves an active paired panel to another frame.
func (s *Server) adminPairFrame(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	t, err := s.Store.MovePanelToken(r.Context(), r.PostForm.Get("id"), r.PostForm.Get("frame_id"))
	if err != nil {
		redirectTo(w, r, pathPair, "Not moved: "+err.Error(), "")
		return
	}
	name := t.Label
	if name == "" {
		name = t.DeviceID
	}
	frame := t.FrameID
	if f, ok, _ := s.Store.Frame(r.Context(), t.FrameID); ok {
		frame = f.Name
	}
	redirectTo(w, r, pathPair, fmt.Sprintf("%s now shows %s.", name, frame), "")
}

func (s *Server) adminPairRevoke(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if err := s.Store.RevokePanelToken(r.Context(), r.PostForm.Get("id")); err != nil {
		redirectTo(w, r, pathPair, "Not revoked: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathPair, "Revoked. That panel's token stopped working.", "")
}

func (s *Server) adminPairDelete(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if err := s.Store.DeletePanelToken(r.Context(), r.PostForm.Get("id")); err != nil {
		redirectTo(w, r, pathPair, "Not removed: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathPair, "Removed.", "")
}
