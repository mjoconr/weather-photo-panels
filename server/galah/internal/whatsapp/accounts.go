package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/mjoconr/galah/internal/store"
	"go.mau.fi/whatsmeow"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// Linked accounts
//
// whatsapp.db can hold several device rows. Every pairing adds one, and whatsmeow only
// removes a row when the server says the device is gone (or on an explicit unlink). So the
// file may hold, for one phone, a current device and stale older ones that were removed on
// the phone while galah was stopped. Logging in as a stale device makes the server answer
// "401: logged out", after which whatsmeow deletes that row.
//
// galah keeps its own list in the accounts table (galah.db). Each account names exactly one
// device row, and galah connects as that device only. Every account runs, reconnects and
// fails on its own. If WhatsApp logs one device out, only that account is marked
// logged_out (whatsmeow deletes the device row). There is no fallback to other rows. Device
// rows that no account names, such as older pairings of the same phone, are never logged in,
// so they cannot cause a 401. They stay in whatsapp.db untouched.
//
// Nothing here sends anything to WhatsApp except the normal login of devices that are
// already paired, a new pairing when the admin starts one, and a Logout when the admin
// unlinks an account.

// AccountStatus is a linked account with its live connection state, for the admin.
type AccountStatus struct {
	store.Account
	State     string // connected, connecting, disconnected, logged_out, disabled
	LastError string
	Warning   string // why the admin should look at it ("" = fine)
}

// storedDevices lists the paired device rows in insertion (rowid) order, oldest first.
// GetAllDevices has no ORDER BY, so SQLite returns them in rowid order.
func (s *Service) storedDevices(ctx context.Context) ([]*wastore.Device, error) {
	all, err := s.container.GetAllDevices(ctx)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, d := range all {
		if d.ID != nil {
			out = append(out, d)
		}
	}
	return out, nil
}

// Start connects every enabled account. On the first run after upgrading (no accounts yet)
// the newest stored device becomes the first account and takes over the existing group
// settings.
func (s *Service) Start(ctx context.Context) error {
	devs, err := s.storedDevices(ctx)
	if err != nil {
		return err
	}
	if err := s.adoptDevices(ctx, devs); err != nil {
		return err
	}
	accs, err := s.st.Accounts(ctx)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	var errs []error
	for _, a := range accs {
		var dev *wastore.Device
		for _, d := range devs {
			if d.ID.String() == a.DeviceJID {
				dev = d
			}
		}
		switch {
		case dev != nil && !a.Enabled:
			used[a.DeviceJID] = true
			s.logf("whatsapp: account %s (%s) is disabled: not connecting", a.JID, a.Name())
		case dev != nil:
			used[a.DeviceJID] = true
			s.logf("whatsapp: account %s (%s): connecting as device %s", a.JID, a.Name(), a.DeviceJID)
			if err := s.startAccount(a.JID, dev); err != nil {
				errs = append(errs, fmt.Errorf("account %s: %w", a.JID, err))
			}
		case a.Status != store.AccountLoggedOut:
			why := "session missing from whatsapp.db: pair this account again"
			if a.DeviceJID == "" {
				why = "no device: pair this account again"
			}
			_ = s.st.MarkAccountLoggedOut(ctx, a.JID, why)
			s.logf("whatsapp: account %s (%s): %s", a.JID, a.Name(), why)
		}
	}
	for _, d := range devs {
		if !used[d.ID.String()] {
			s.logf("whatsapp: not connecting stored device %s: no account uses it (an older pairing). It is left untouched.", d.ID)
		}
	}
	return errors.Join(errs...)
}

// adoptDevices creates account rows for paired devices galah does not know yet. On the
// first run after upgrading it adopts the newest stored device (the current pairing, not
// an older stale row) as the first account and gives it the legacy group settings. Later it
// adopts only phones without an account row (a pairing whose row was never written),
// again by their newest device. Nothing is sent to WhatsApp here.
func (s *Service) adoptDevices(ctx context.Context, devs []*wastore.Device) error {
	accs, err := s.st.Accounts(ctx)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, a := range accs {
		have[a.JID] = true
	}
	newest := map[string]*wastore.Device{}
	var users []string
	for _, d := range devs {
		u := d.ID.ToNonAD().String()
		if newest[u] == nil {
			users = append(users, u)
		}
		newest[u] = d // later rows are newer
	}
	if len(accs) == 0 && len(devs) > 0 { // first account: the newest pairing overall
		last := devs[len(devs)-1]
		users = append([]string{last.ID.ToNonAD().String()}, users...)
	}
	n := len(accs)
	for _, u := range users {
		if have[u] {
			continue
		}
		d := newest[u]
		n++
		if _, err := s.st.SaveAccountDevice(ctx, u, d.ID.String(), d.ID.User, d.PushName, fmt.Sprintf("Account %d", n)); err != nil {
			return err
		}
		have[u] = true
		s.logf("whatsapp: adopted stored device %s as account %s", d.ID, u)
		if len(accs) == 0 && n == 1 {
			moved, err := s.st.AdoptLegacyGroups(ctx, u)
			if err != nil {
				return err
			}
			s.logf("whatsapp: existing group settings (%d groups) now belong to account %s", moved, u)
		}
	}
	return nil
}

// startAccount builds and connects the account's client. Later reconnects use the
// per-account backoff in reconnect.go. If the account is already running, a pending
// reconnect is brought forward to now (unless reconnecting is halted).
func (s *Service) startAccount(acc string, dev *wastore.Device) error {
	s.mu.Lock()
	if s.accts == nil {
		s.accts = map[string]*acct{}
	}
	if old := s.accts[acc]; old != nil && old.client != nil {
		retry := old.rcPending && old.halted == "" && !old.connecting && !s.closed
		var c *whatsmeow.Client
		var seq uint64
		if retry {
			if old.rcTimer != nil {
				old.rcTimer.Stop()
				old.rcTimer = nil
			}
			old.rcSeq++
			seq, c = old.rcSeq, old.client
		}
		s.mu.Unlock()
		if retry {
			go s.reconnectNow(acc, c, seq)
		}
		return nil // already running
	}
	c := s.buildClient(dev)
	a := &acct{jid: acc, client: c, connecting: true}
	s.accts[acc] = a
	s.mu.Unlock()
	if err := c.Connect(); err != nil {
		// No network yet (for example galah started before the router): keep trying with backoff.
		s.scheduleReconnect(acc, c, "connect failed: "+err.Error(), store.AccountDisconnected)
		return err
	}
	return nil
}

// onPaired runs when a new device finished pairing: it becomes an account (or the new
// device of an existing one) and keeps running as that account.
func (s *Service) onPaired(c *whatsmeow.Client, e *events.PairSuccess) {
	ctx := s.rootContext()
	acc := e.ID.ToNonAD().String()
	accs, _ := s.st.Accounts(ctx)
	isNew, err := s.st.SaveAccountDevice(ctx, acc, e.ID.String(), e.ID.User, "", fmt.Sprintf("Account %d", len(accs)+1))
	if err != nil {
		s.logf("whatsapp: paired as %s but could not save the account: %v", e.ID, err)
	}
	if isNew && len(accs) == 0 {
		_, _ = s.st.AdoptLegacyGroups(ctx, acc)
	}
	s.mu.Lock()
	if s.accts == nil {
		s.accts = map[string]*acct{}
	}
	old := s.accts[acc]
	if old != nil {
		old.stopAccountTimers()
	}
	s.accts[acc] = &acct{jid: acc, client: c, connecting: true}
	if s.pairClient == c {
		s.pairClient, s.pairing, s.qr, s.pairErr = nil, false, nil, ""
	}
	s.mu.Unlock()
	if old != nil && old.client != nil && old.client != c {
		// the same phone paired again: retire its previous device locally (nothing sent)
		old.client.Disconnect()
		if old.client.Store != nil && old.client.Store.ID != nil {
			_ = old.client.Store.Delete(ctx)
		}
	}
	s.logf("whatsapp: paired as %s (account %s, new: %v)", e.ID, acc, isNew)
}

// onLoggedOut runs after the server said device id is gone. Only the account using that
// device is affected; the other accounts keep running.
func (s *Service) onLoggedOut(c *whatsmeow.Client, id types.JID, e *events.LoggedOut) {
	ctx := s.rootContext()
	reason := fmt.Sprintf("logged out by WhatsApp (%v)", e.Reason)
	acc := ""
	s.mu.Lock()
	for jid, a := range s.accts {
		if a.client == c && c != nil {
			acc = jid
			a.stopAccountTimers()
			a.client, a.connected, a.connecting, a.lastErr = nil, false, false, reason
		}
	}
	if c != nil && s.pairClient == c {
		s.pairClient, s.pairing, s.qr, s.pairErr = nil, false, nil, reason
	}
	s.mu.Unlock()
	if acc == "" && !id.IsEmpty() && c == nil { // tests, or a client already dropped
		acc = id.ToNonAD().String()
	}
	if acc != "" {
		if a, ok, _ := s.st.AccountByJID(ctx, acc); ok && (a.DeviceJID == id.String() || a.DeviceJID == "") {
			_ = s.st.MarkAccountLoggedOut(ctx, acc, reason)
		}
	}
	s.logf("whatsapp: device %s was removed by the server (reason %v, on connect: %v): account %s needs pairing again; other accounts are not affected", id, e.Reason, e.OnConnect, acc)
	s.dropDevice(ctx, id)
}

// dropDevice removes one stored device row that the server has said is gone (idempotent:
// whatsmeow normally already did this).
func (s *Service) dropDevice(ctx context.Context, id types.JID) {
	if id.IsEmpty() || s.container == nil {
		return
	}
	all, err := s.container.GetAllDevices(ctx)
	if err != nil {
		return
	}
	for _, d := range all {
		if d.ID != nil && *d.ID == id {
			if err := s.container.DeleteDevice(ctx, d); err != nil {
				s.logf("whatsapp: could not remove device %s: %v", id, err)
			}
		}
	}
}

// Accounts lists the linked accounts with their live state, oldest first.
func (s *Service) Accounts(ctx context.Context) ([]AccountStatus, error) {
	accs, err := s.st.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]AccountStatus, 0, len(accs))
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range accs {
		x := AccountStatus{Account: a, State: a.Status, LastError: a.LastDisconnectReason}
		if r := s.accts[a.JID]; r != nil && r.client != nil {
			switch {
			case r.connected && r.client.IsConnected():
				x.State = store.AccountConnected
			case r.connecting:
				x.State = "connecting"
			default:
				x.State = store.AccountDisconnected
			}
			if r.lastErr != "" {
				x.LastError = r.lastErr
			}
		} else if a.Status == store.AccountConnected {
			x.State = store.AccountDisconnected
		}
		if !a.Enabled && a.Status != store.AccountLoggedOut {
			x.State = "disabled"
		}
		x.Warning = a.Warning(now)
		out = append(out, x)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// SetAccountEnabled turns an account on (connect) or off (disconnect, nothing unlinked).
func (s *Service) SetAccountEnabled(ctx context.Context, acc string, on bool) error {
	a, ok, err := s.st.AccountByJID(ctx, acc)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("no such account")
	}
	if err := s.st.SetAccountEnabled(ctx, acc, on); err != nil {
		return err
	}
	if !on {
		s.mu.Lock()
		r := s.accts[acc]
		delete(s.accts, acc)
		if r != nil {
			r.stopAccountTimers()
		}
		s.mu.Unlock()
		if r != nil && r.client != nil {
			r.client.Disconnect()
		}
		if a.Status != store.AccountLoggedOut {
			_ = s.st.SetAccountStatus(ctx, acc, store.AccountDisconnected, "disabled in admin")
		}
		return nil
	}
	devs, err := s.storedDevices(ctx)
	if err != nil {
		return err
	}
	for _, d := range devs {
		if d.ID.String() == a.DeviceJID {
			return s.startAccount(acc, d)
		}
	}
	return errors.New("this account has no stored session: pair it again")
}

// Unlink removes an account: its device is logged out (Linked Devices -> removed) if it is
// connected, or deleted locally otherwise, and the account leaves the list. Its group
// settings stay, so pairing the same phone again restores them. Other accounts are not
// touched.
func (s *Service) Unlink(ctx context.Context, acc string) error {
	a, ok, err := s.st.AccountByJID(ctx, acc)
	if err != nil {
		return err
	}
	s.mu.Lock()
	r := s.accts[acc]
	delete(s.accts, acc)
	if r != nil {
		r.stopAccountTimers()
	}
	s.mu.Unlock()
	var firstErr error
	if r != nil && r.client != nil && r.client.Store != nil && r.client.Store.ID != nil {
		lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		if err := r.client.Logout(lctx); err != nil {
			r.client.Disconnect()
			if derr := r.client.Store.Delete(lctx); derr != nil {
				firstErr = fmt.Errorf("logout: %v; local delete: %w", err, derr)
			}
			s.logf("whatsapp: unlink %s: logout failed (%v); session deleted locally - remove it under Linked Devices on the phone", acc, err)
		}
		cancel()
	} else {
		if r != nil && r.client != nil {
			r.client.Disconnect()
		}
		if ok && a.DeviceJID != "" {
			if id, err := types.ParseJID(a.DeviceJID); err == nil {
				s.dropDevice(ctx, id)
			}
		}
	}
	if ok {
		if err := s.st.DeleteAccount(ctx, acc); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	s.logf("whatsapp: account %s unlinked", acc)
	return firstErr
}
