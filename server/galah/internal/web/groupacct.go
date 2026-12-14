package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/mjoconr/galah/internal/store"
	"github.com/mjoconr/galah/internal/whatsapp"
)

// accountPick is one choice of the account filter on the groups page.
type accountPick struct {
	JID, Name, URL string
	On             bool
}

// accountsFor lists the linked accounts (oldest first) with display names. With WhatsApp
// disabled it reads the stored list.
func (s *Server) accountsFor(ctx context.Context) []whatsapp.AccountStatus {
	if s.WA != nil {
		if a, err := s.WA.Accounts(ctx); err == nil {
			return a
		}
	}
	stored, _ := s.Store.Accounts(ctx)
	out := make([]whatsapp.AccountStatus, 0, len(stored))
	for _, a := range stored {
		out = append(out, whatsapp.AccountStatus{Account: a, State: a.Status})
	}
	return out
}

func (s *Server) adminGroupsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := s.base(r, "groups", "Groups", "Tick the WhatsApp groups whose photos should appear on the frame, then save. Each linked account has its own ticks and forwarded setting. History backfill shows photos found from before pairing.")
	d.WAEnabled = s.WA != nil

	accs := s.accountsFor(ctx)
	names := map[string]string{}
	for _, a := range accs {
		names[a.JID] = a.Name()
	}
	primary := "" // groups only known from history or the video archive are shown here
	if len(accs) > 0 {
		primary = accs[0].JID
	}
	filter := r.URL.Query().Get("account")
	d.AccountFilter = filter
	d.GroupsBack = pathGroups
	if filter != "" {
		d.GroupsBack += "?" + url.Values{"account": {filter}}.Encode()
	}

	type key struct{ acc, jid string }
	rows := map[key]*groupRow{}
	var order []key
	get := func(acc, jid string) *groupRow {
		k := key{acc, jid}
		if row, ok := rows[k]; ok {
			return row
		}
		row := &groupRow{Account: acc, JID: jid}
		rows[k] = row
		order = append(order, k)
		return row
	}
	stored := map[key]bool{}
	known, _ := s.Store.Groups(ctx)
	for _, g := range known {
		acc := g.Account
		if acc == "" && primary != "" {
			acc = primary // legacy rows not yet adopted
		}
		row := get(acc, g.JID)
		row.Name, row.Enabled, row.IncludeForwarded = g.Name, g.Enabled, g.IncludeForwarded
		stored[key{acc, g.JID}] = true
	}
	hasJID := func(jid string) bool {
		for k := range rows {
			if k.jid == jid {
				return true
			}
		}
		return false
	}
	backfill, _ := s.Store.BackfillCounts(ctx)
	videos, _ := s.Store.VideoCountsByChat(ctx)
	stats, _ := s.Store.ChatPhotoStats(ctx)
	skipped, _ := s.Store.SkippedCounts(ctx)
	livePhotos, _ := s.Store.LivePhotoCountsByChat(ctx)
	for jid, c := range backfill { // groups seen only in history sync still need a tick box
		if !hasJID(jid) && c.Any() {
			get(primary, jid)
		}
	}
	for jid, c := range videos { // likewise for a group that has only videos
		if !hasJID(jid) && c.Any() {
			get(primary, jid)
		}
	}
	if s.WA != nil {
		d.Status = s.WA.Status()
		if d.Status.Connected {
			if joined, err := s.WA.ListJoinedGroups(ctx); err != nil {
				d.GroupsNote = "Could not list groups: " + err.Error()
			} else {
				for _, g := range joined {
					row := get(g.Account, g.JID)
					if g.Name != "" {
						row.Name = g.Name
					}
					row.Joined = true
				}
			}
		} else if d.Status.Paired {
			d.GroupsNote = "Connect WhatsApp to refresh the group list."
		}
	}
	defInclude := !s.Store.SkipForwarded(ctx) // groups without a row yet follow the default
	multi := len(accs) > 1
	for _, k := range order {
		row := *rows[k]
		if !stored[k] {
			row.IncludeForwarded = defInclude
		}
		row.Key = groupKey(row.Account, row.JID)
		row.AccountName = names[row.Account]
		if row.AccountName == "" && row.Account != "" {
			row.AccountName = strings.SplitN(row.Account, "@", 2)[0] + " (unlinked)"
		}
		row.Backfill = backfill[row.JID]
		row.Videos = videos[row.JID]
		row.Stats = stats[row.JID]
		row.NotStored = skipped[row.JID]
		row.Live = livePhotos[row.JID]
		if !row.Stats.LastPhoto.IsZero() {
			row.LastPhoto = row.Stats.LastPhoto.In(s.loc).Format("2 Jan 2006 3:04 PM")
		}
		row.NotStoredQS = url.Values{"chat": {row.JID}}.Encode()
		if filter != "" && row.Account != filter {
			// keep the hidden row's settings: the form only saves the rows it shows
			d.HiddenGroups = append(d.HiddenGroups, row)
			continue
		}
		d.Groups = append(d.Groups, row)
	}
	sortGroups(d.Groups)
	if multi || filter != "" || len(accs) > 0 {
		d.AccountPicks = append(d.AccountPicks, accountPick{Name: "All accounts", URL: pathGroups, On: filter == ""})
		for _, a := range accs {
			d.AccountPicks = append(d.AccountPicks, accountPick{JID: a.JID, Name: a.Name(), URL: pathGroups + "?" + url.Values{"account": {a.JID}}.Encode(), On: filter == a.JID})
		}
		d.ShowAccounts = multi || filter != ""
	}
	s.render(w, "groups.html", "layout", d)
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
				if g.Name != "" {
					names[groupKey(g.Account, g.JID)] = g.Name
				}
			}
		}
	}
	include := map[string]bool{}
	for _, j := range r.PostForm["include_forwarded"] {
		include[j] = true
	}
	fwdForm := r.PostForm.Get("fwd_form") != "" // the page sent the per-group forwarded toggles
	n, requeued := 0, 0
	for _, k := range r.PostForm["known"] {
		acc, jid := splitGroupKey(k)
		if !strings.HasSuffix(jid, "@g.us") { // only groups, never DMs
			continue
		}
		was := s.Store.IncludeForwardedFor(ctx, acc, jid)
		if acc == "" {
			if g, ok, _ := s.Store.Group(ctx, jid); ok {
				was = g.IncludeForwarded
			}
		}
		if err := s.Store.UpsertGroup(ctx, store.WatchedGroup{Account: acc, JID: jid, Name: names[groupKey(acc, jid)], Enabled: enabled[k]}); err != nil {
			redirectTo(w, r, pathGroups, "Saving groups failed: "+err.Error(), "")
			return
		}
		if fwdForm && include[k] != was {
			var err error
			if acc == "" {
				err = s.Store.SetIncludeForwarded(ctx, jid, include[k])
			} else {
				err = s.Store.SetIncludeForwardedFor(ctx, acc, jid, include[k])
			}
			if err != nil {
				redirectTo(w, r, pathGroups, "Saving groups failed: "+err.Error(), "")
				return
			}
			if include[k] {
				if rec, ok := s.WA.(forwardedRecoverer); ok {
					i, v := rec.RecoverForwarded(ctx, jid)
					requeued += i + v
				}
			}
		}
		if enabled[k] {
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
	back := pathGroups
	if f := r.PostForm.Get("account_filter"); f != "" {
		back += "?" + url.Values{"account": {f}}.Encode()
	}
	redirectTo(w, r, back, msg, "")
}
