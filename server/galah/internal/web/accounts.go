package web

import (
	"encoding/base64"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/mjoconr/galah/internal/store"
	"github.com/mjoconr/galah/internal/whatsapp"
)

// acctAction is one button on the accounts page.
type acctAction struct {
	Path    string
	Label   string
	Value   string
	Class   string
	Confirm string
}

// acctRow is one linked account on /admin/accounts.
type acctRow struct {
	JID           string
	Label         string
	Name          string
	Phone         string
	PushName      string
	State         string
	Enabled       bool
	LastConnected string
	LastReason    string
	Warning       string
	Groups        int // ticked groups of this account
	Actions       []acctAction
}

func templateURL(png []byte) template.URL {
	return template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
}

func fmtTime(t time.Time, loc *time.Location) string {
	if t.IsZero() {
		return "never"
	}
	return t.In(loc).Format("2 Jan 2006 3:04 PM")
}

func firstStr(v ...string) string {
	for _, x := range v {
		if x != "" {
			return x
		}
	}
	return ""
}

func (s *Server) adminAccountsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := s.base(r, "accounts", "WhatsApp accounts", "Link one or more of your WhatsApp accounts as companion devices. Each account only reads photos from the groups ticked for it, and galah never sends or marks anything read.")
	d.WAEnabled = s.WA != nil
	if s.WA == nil {
		s.render(w, "accounts.html", "layout", d)
		return
	}
	d.Status = s.WA.Status()
	if png, ok := s.WA.CurrentQRPNG(); ok {
		d.QR = templateURL(png)
	}
	d.Refresh = d.Status.State == whatsapp.StatePairing
	accs, err := s.WA.Accounts(ctx)
	if err != nil {
		d.GroupsNote = "Could not read the accounts: " + err.Error()
	}
	groups, _ := s.Store.Groups(ctx)
	ticked := map[string]int{}
	for _, g := range groups {
		if g.Enabled {
			ticked[g.Account]++
		}
	}
	for _, a := range accs {
		row := acctRow{JID: a.JID, Label: a.Label, Name: a.Name(), Phone: a.Phone, PushName: a.PushName, State: a.State, Enabled: a.Enabled,
			LastConnected: fmtTime(a.LastConnectedAt, s.loc), LastReason: a.LastDisconnectReason, Warning: a.Warning, Groups: ticked[a.JID]}
		if a.Enabled && a.Status != store.AccountLoggedOut {
			row.Actions = append(row.Actions, acctAction{Path: pathAccounts + "/enable", Label: "Disable", Value: "0"})
		} else if a.Status != "logged_out" && a.DeviceJID != "" {
			row.Actions = append(row.Actions, acctAction{Path: pathAccounts + "/enable", Label: "Enable", Value: "1"})
		}
		row.Actions = append(row.Actions, acctAction{Path: pathAccounts + "/unlink", Label: "Unlink", Class: "bad",
			Confirm: "Unlink this WhatsApp account from galah? Its group settings are kept if you pair the same phone again."})
		d.Accounts = append(d.Accounts, row)
		if row.Warning != "" {
			d.Warnings = append(d.Warnings, row.Name+": "+row.Warning)
		}
	}
	s.render(w, "accounts.html", "layout", d)
}

func (s *Server) adminWhatsAppRedirect(w http.ResponseWriter, r *http.Request) {
	u := pathAccounts
	if q := r.URL.RawQuery; q != "" {
		u += "?" + q
	}
	http.Redirect(w, r, u, http.StatusSeeOther)
}

// ---- account actions ----

func (s *Server) accountForm(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.WA == nil {
		redirectTo(w, r, pathAccounts, "WhatsApp is disabled on this server.", "")
		return "", false
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return "", false
	}
	acc := strings.TrimSpace(r.PostForm.Get("account"))
	if acc == "" || !strings.Contains(acc, "@") {
		redirectTo(w, r, pathAccounts, "Unknown account.", "")
		return "", false
	}
	return acc, true
}

func (s *Server) adminAccountRename(w http.ResponseWriter, r *http.Request) {
	acc, ok := s.accountForm(w, r)
	if !ok {
		return
	}
	label := strings.TrimSpace(r.PostForm.Get("label"))
	if len([]rune(label)) > 40 {
		label = string([]rune(label)[:40])
	}
	if err := s.Store.SetAccountLabel(r.Context(), acc, label); err != nil {
		redirectTo(w, r, pathAccounts, "Renaming failed: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathAccounts, "Account renamed.", "")
}

func (s *Server) adminAccountEnable(w http.ResponseWriter, r *http.Request) {
	acc, ok := s.accountForm(w, r)
	if !ok {
		return
	}
	on := r.PostForm.Get("enabled") == "1"
	if err := s.WA.SetAccountEnabled(r.Context(), acc, on); err != nil {
		redirectTo(w, r, pathAccounts, "Could not change the account: "+err.Error(), "")
		return
	}
	if on {
		redirectTo(w, r, pathAccounts, "Account enabled: connecting.", "")
		return
	}
	redirectTo(w, r, pathAccounts, "Account disabled: galah stops listening to it. It stays linked on the phone.", "")
}

func (s *Server) adminAccountUnlink(w http.ResponseWriter, r *http.Request) {
	acc, ok := s.accountForm(w, r)
	if !ok {
		return
	}
	msg := "Account unlinked. Its group settings are kept."
	if err := s.WA.Unlink(r.Context(), acc); err != nil {
		msg = "Unlinked locally, but WhatsApp reported: " + err.Error()
	}
	redirectTo(w, r, pathAccounts, msg, "")
}

// groupKey is the form value of one (account, group) row.
func groupKey(account, jid string) string {
	if account == "" {
		return jid // legacy rows: plain jid, as before multi-account
	}
	return account + "|" + jid
}

func splitGroupKey(k string) (account, jid string) {
	if !strings.Contains(k, "|") {
		return "", k // a form from before multi-account
	}
	account, jid, _ = strings.Cut(k, "|")
	return account, jid
}
