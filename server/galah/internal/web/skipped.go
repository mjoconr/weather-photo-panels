package web

import (
	"context"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/mjoconr/galah/internal/store"
)

const pathSkipped = "/admin/not-downloaded"

// groupRow additions are filled by adminGroupsPage.

type skipRow struct {
	ID        string
	Chat      string
	ChatName  string
	MsgID     string
	Sender    string
	When      string
	Type      string
	Reason    string
	Attempts  int
	LastError string
	Keys      string // "kept", "none", "view-once"
	Retryable bool
	State     string
	SeenVia   string
	StateTag  string // readable label for a resolved record
}

type reasonPick struct {
	Value, Label string
	Count        int
	Selected     bool
}

var reasonLabels = map[string]string{
	store.SkipViewOnce:    "view-once (never downloaded)",
	store.SkipForwarded:   "forwarded (skip setting)",
	store.SkipOversize:    "over the size limit",
	store.SkipSticker:     "sticker",
	store.SkipExpired:     "expired on WhatsApp (404/410/403)",
	store.SkipDownload:    "download error",
	store.SkipIngest:      "could not be stored",
	store.SkipGaveUp:      "gave up after retries",
	store.SkipUnavailable: "unavailable",
}

func reasonLabel(r string) string {
	if l, ok := reasonLabels[r]; ok {
		return l
	}
	return r
}

func (s *Server) chatNames() map[string]string {
	names := map[string]string{}
	if gs, err := s.Store.Groups(context.Background()); err == nil {
		for _, g := range gs {
			names[g.JID] = g.Name
		}
	}
	return names
}

func (s *Server) skipFilter(r *http.Request) store.SkippedFilter {
	q := r.URL.Query()
	f := store.SkippedFilter{Chat: q.Get("chat"), Reason: q.Get("reason"), State: q.Get("state")}
	if f.State != "all" && f.State != store.SkippedRecovered && f.State != store.SkippedDuplicate {
		f.State = ""
	}
	return f
}

func (s *Server) skipRows(r *http.Request, f store.SkippedFilter) ([]skipRow, error) {
	list, err := s.Store.ListSkipped(r.Context(), f)
	if err != nil {
		return nil, err
	}
	names := s.chatNames()
	var out []skipRow
	for _, k := range list {
		row := skipRow{
			ID: k.ID, Chat: k.ChatJID, ChatName: names[k.ChatJID], MsgID: k.MsgID, Sender: k.SenderName,
			When: k.TakenAt.In(s.loc).Format("2 Jan 2006 3:04 PM"), Type: k.MediaType, Reason: reasonLabel(k.Reason),
			Attempts: k.Attempts, LastError: k.LastError, State: k.State, SeenVia: k.SeenVia,
			Retryable: k.Retryable() && k.MediaType != store.MediaSticker,
		}
		switch k.State {
		case store.SkippedRecovered:
			row.StateTag = "saved later"
		case store.SkippedDuplicate:
			row.StateTag = "Already saved (duplicate)"
		}
		if k.LivePhoto {
			row.Type = "live photo"
		}
		if row.Sender == "" {
			row.Sender = k.SenderJID
		}
		switch {
		case k.Reason == store.SkipViewOnce:
			row.Keys = "view-once: metadata only"
		case len(k.Media) > 0:
			row.Keys = "kept"
		default:
			row.Keys = "none (cannot retry)"
		}
		out = append(out, row)
	}
	return out, nil
}

func (s *Server) adminSkippedPage(w http.ResponseWriter, r *http.Request) {
	f := s.skipFilter(r)
	d := s.base(r, "groups", "Not downloaded", "Media messages galah saw but did not store. Select some and retry to try the normal download from WhatsApp again. Nothing is sent to WhatsApp or to anyone's phone.")
	rows, err := s.skipRows(r, f)
	if err != nil {
		http.Error(w, "database error", http.StatusInternalServerError)
		return
	}
	d.Skipped = rows
	d.SkipChat, d.SkipReason, d.SkipState = f.Chat, f.Reason, f.State
	names := s.chatNames()
	chats, _ := s.Store.SkippedChats(r.Context())
	for _, c := range chats {
		label := c
		if names[c] != "" {
			label = names[c]
		}
		d.SkipChats = append(d.SkipChats, pick{Value: c, Label: label, Checked: c == f.Chat})
	}
	counts, _ := s.Store.SkippedReasonCounts(r.Context(), f.Chat)
	for reason, n := range counts {
		d.SkipReasons = append(d.SkipReasons, reasonPick{Value: reason, Label: reasonLabel(reason), Count: n, Selected: reason == f.Reason})
	}
	sort.Slice(d.SkipReasons, func(i, j int) bool { return d.SkipReasons[i].Label < d.SkipReasons[j].Label })
	q := url.Values{}
	if f.Chat != "" {
		q.Set("chat", f.Chat)
	}
	if f.Reason != "" {
		q.Set("reason", f.Reason)
	}
	if f.State != "" {
		q.Set("state", f.State)
	}
	d.SkipExport = q.Encode()
	d.SkipRetryOn = s.WA != nil
	s.render(w, "skipped.html", "layout", d)
}

func (s *Server) adminSkippedExport(w http.ResponseWriter, r *http.Request) {
	f := s.skipFilter(r)
	list, err := s.Store.ListSkipped(r.Context(), f)
	if err != nil {
		http.Error(w, "database error", http.StatusInternalServerError)
		return
	}
	names := s.chatNames()
	format := r.URL.Query().Get("format")
	if format == "json" {
		type item struct {
			ChatJID    string `json:"chat_jid"`
			ChatName   string `json:"chat_name"`
			MsgID      string `json:"message_id"`
			SenderJID  string `json:"sender_jid"`
			SenderName string `json:"sender_name"`
			Timestamp  string `json:"timestamp"`
			MediaType  string `json:"media_type"`
			Reason     string `json:"reason"`
			Attempts   int    `json:"attempts"`
			LastError  string `json:"last_error"`
			State      string `json:"state"`
			SeenVia    string `json:"seen_via"`
			MediaHex   string `json:"download_fields_hex,omitempty"`
			LivePhoto  bool   `json:"live_photo"`
		}
		out := []item{}
		for _, k := range list {
			out = append(out, item{k.ChatJID, names[k.ChatJID], k.MsgID, k.SenderJID, k.SenderName, k.TakenAt.UTC().Format("2006-01-02T15:04:05Z"),
				k.MediaType, k.Reason, k.Attempts, k.LastError, k.State, k.SeenVia, hex.EncodeToString(k.Media), k.LivePhoto})
		}
		w.Header().Set("Content-Disposition", `attachment; filename="not-downloaded.json"`)
		writeJSON(w, http.StatusOK, out)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="not-downloaded.csv"`)
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"chat_jid", "chat_name", "message_id", "sender_jid", "sender_name", "timestamp", "media_type", "reason", "attempts", "last_error", "state", "seen_via", "download_fields_hex", "live_photo"})
	for _, k := range list {
		_ = cw.Write([]string{k.ChatJID, names[k.ChatJID], k.MsgID, k.SenderJID, k.SenderName, k.TakenAt.UTC().Format("2006-01-02T15:04:05Z"),
			k.MediaType, k.Reason, fmt.Sprint(k.Attempts), k.LastError, k.State, k.SeenVia, hex.EncodeToString(k.Media), fmt.Sprint(k.LivePhoto)})
	}
	cw.Flush()
}

func (s *Server) adminSkippedRetry(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	back := pathSkipped
	if q := r.PostForm.Get("back"); q != "" {
		back += "?" + q
	}
	ids := r.PostForm["id"]
	if len(ids) == 0 {
		redirectTo(w, r, back, "Nothing selected.", "")
		return
	}
	if len(ids) > 200 {
		ids = ids[:200]
	}
	rw, ok := s.WA.(skippedRetrier)
	if !ok {
		redirectTo(w, r, back, "WhatsApp is not available, so nothing was retried.", "")
		return
	}
	res := rw.RetrySkipped(r.Context(), ids)
	msg := fmt.Sprintf("Retried %d: %d recovered, %d failed, %d not retryable.", res.Requested, res.Recovered, res.Failed, res.Skipped)
	if res.Offline {
		msg += " WhatsApp is not connected, so the rest were left alone."
	}
	if len(res.Notes) > 0 {
		msg += " " + strings.Join(res.Notes, "; ")
	}
	redirectTo(w, r, back, msg, "")
}
