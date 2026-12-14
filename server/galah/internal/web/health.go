package web

import (
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/mjoconr/galah/internal/store"
)

// Health for local monitoring.
//
// GET /healthz is meant for a monitor running on the same machine. A direct request from
// loopback is answered without a token. Any other request needs
// "Authorization: Bearer <GALAH_HEALTH_TOKEN>", and is refused when no token is set.
// A request that a reverse proxy forwarded (it carries X-Forwarded-For, X-Real-IP or
// Forwarded) is never treated as local, even though the proxy connects from loopback.
// /healthz is not meant to be published through the reverse proxy.
//
// GET /livez always answers {"ok":true}: it only says the process is up.

// healthMinFreeBytes: less free disk than this makes ok false.
const healthMinFreeBytes = 1 << 30

type healthAccount struct {
	Label           string  `json:"label"`
	Status          string  `json:"status"`
	LastConnectedAt *string `json:"last_connected_at"`
	Warning         bool    `json:"warning"`
}

type healthReport struct {
	OK                 bool            `json:"ok"`
	Version            string          `json:"version"`
	UptimeSeconds      int64           `json:"uptime_seconds"`
	Accounts           []healthAccount `json:"accounts"`
	LastIngestAt       *string         `json:"last_ingest_at"`
	FailedDownloads24h int             `json:"failed_downloads_24h"`
	DiskFreeBytes      *uint64         `json:"disk_free_bytes"`
}

func rfc3339(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	v := t.UTC().Format(time.RFC3339)
	return &v
}

func (s *Server) livez(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// localRequest reports a direct request from this machine.
func localRequest(r *http.Request) bool {
	for _, h := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded"} {
		if r.Header.Get(h) != "" {
			return false
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !localRequest(r) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if s.HealthToken == "" || !ok || !tokenEqual(strings.TrimSpace(tok), s.HealthToken) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="galah health"`)
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
	}
	ctx := r.Context()
	now := time.Now()
	rep := healthReport{OK: true, Version: s.Version, Accounts: []healthAccount{}}
	if rep.Version == "" {
		rep.Version = "dev"
	}
	if !s.Started.IsZero() {
		rep.UptimeSeconds = int64(now.Sub(s.Started).Seconds())
	}
	for _, a := range s.accountsFor(ctx) {
		st := a.State
		if st == "" {
			st = a.Status
		}
		warn := a.Warning
		if warn == "" && a.Status == store.AccountLoggedOut {
			warn = "logged out"
		}
		rep.Accounts = append(rep.Accounts, healthAccount{Label: a.Name(), Status: st, LastConnectedAt: rfc3339(a.LastConnectedAt), Warning: warn != ""})
		if warn != "" {
			rep.OK = false
		}
	}
	rep.LastIngestAt = rfc3339(s.Store.LastIngestAt(ctx))
	rep.FailedDownloads24h = s.Store.FailedDownloadsSince(ctx, now.Add(-24*time.Hour))
	if s.DataDir != "" {
		var st syscall.Statfs_t
		if err := syscall.Statfs(s.DataDir, &st); err == nil {
			free := uint64(st.Bavail) * uint64(st.Bsize)
			rep.DiskFreeBytes = &free
			if free < healthMinFreeBytes {
				rep.OK = false
			}
		}
	}
	writeJSON(w, http.StatusOK, rep)
}
