package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const schemaAccounts = `
CREATE TABLE IF NOT EXISTS accounts (
	jid                    TEXT PRIMARY KEY,
	device_jid             TEXT NOT NULL DEFAULT '',
	phone                  TEXT NOT NULL DEFAULT '',
	push_name              TEXT NOT NULL DEFAULT '',
	label                  TEXT NOT NULL DEFAULT '',
	enabled                INTEGER NOT NULL DEFAULT 1,
	status                 TEXT NOT NULL DEFAULT 'disconnected',
	last_connected_at      INTEGER NOT NULL DEFAULT 0,
	last_disconnect_reason TEXT NOT NULL DEFAULT '',
	created_at             INTEGER NOT NULL
);
`

// Account states.
const (
	AccountConnected    = "connected"
	AccountDisconnected = "disconnected"
	AccountLoggedOut    = "logged_out"
)

// AccountStaleAfter is how long an account may go without connecting before the admin
// warns. WhatsApp drops a linked device after roughly 14 days without its primary phone.
const AccountStaleAfter = 10 * 24 * time.Hour

// Account is one linked WhatsApp account (one phone number). DeviceJID is the whatsmeow
// companion device galah connects as for it.
type Account struct {
	JID                  string // user JID without device part
	DeviceJID            string // whatsmeow device to connect as ("" = none: pair again)
	Phone                string
	PushName             string
	Label                string
	Enabled              bool
	Status               string
	LastConnectedAt      time.Time // zero = never
	LastDisconnectReason string
	CreatedAt            time.Time
}

// Name is the label, or the push name or phone number when there is no label.
func (a Account) Name() string {
	for _, v := range []string{a.Label, a.PushName, a.Phone, a.JID} {
		if v != "" {
			return v
		}
	}
	return "account"
}

// Warning says why the admin should look at this account ("" = fine).
func (a Account) Warning(now time.Time) string {
	switch {
	case a.Status == AccountLoggedOut:
		return "Logged out by WhatsApp. Pair this account again."
	case !a.Enabled:
		return ""
	case a.Status == AccountConnected:
		return ""
	case a.LastConnectedAt.IsZero() && now.Sub(a.CreatedAt) > AccountStaleAfter:
		return "Has never connected. Check that the phone is online."
	case !a.LastConnectedAt.IsZero() && now.Sub(a.LastConnectedAt) > AccountStaleAfter:
		return "No connection for more than 10 days. WhatsApp logs out a linked device after about 14 days if the phone stays offline: turn the phone on and open WhatsApp."
	}
	return ""
}

const accountCols = "jid, device_jid, phone, push_name, label, enabled, status, last_connected_at, last_disconnect_reason, created_at"

func scanAccount(sc interface{ Scan(...any) error }) (Account, error) {
	var a Account
	var en int
	var last, created int64
	err := sc.Scan(&a.JID, &a.DeviceJID, &a.Phone, &a.PushName, &a.Label, &en, &a.Status, &last, &a.LastDisconnectReason, &created)
	a.Enabled = en != 0
	if last > 0 {
		a.LastConnectedAt = time.Unix(last, 0).UTC()
	}
	a.CreatedAt = time.Unix(created, 0).UTC()
	return a, err
}

// Accounts lists the linked accounts, oldest first.
func (s *Store) Accounts(ctx context.Context) ([]Account, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+accountCols+" FROM accounts ORDER BY created_at, jid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AccountByJID returns one account.
func (s *Store) AccountByJID(ctx context.Context, jid string) (Account, bool, error) {
	a, err := scanAccount(s.db.QueryRowContext(ctx, "SELECT "+accountCols+" FROM accounts WHERE jid = ?", jid))
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, false, nil
	}
	return a, err == nil, err
}

// SaveAccountDevice records that the account (re)paired as deviceJID. A new account is
// created enabled with the given label; an existing one keeps its label and is enabled
// again. It reports whether the account is new.
func (s *Store) SaveAccountDevice(ctx context.Context, jid, deviceJID, phone, pushName, label string) (bool, error) {
	now := time.Now().Unix()
	res, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO accounts (jid, device_jid, phone, push_name, label, enabled, status, created_at) VALUES (?, ?, ?, ?, ?, 1, ?, ?)",
		jid, deviceJID, phone, pushName, label, AccountDisconnected, now)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return true, nil
	}
	_, err = s.db.ExecContext(ctx, "UPDATE accounts SET device_jid = ?, phone = CASE WHEN ? <> '' THEN ? ELSE phone END, push_name = CASE WHEN ? <> '' THEN ? ELSE push_name END, enabled = 1, status = CASE WHEN status = ? THEN ? ELSE status END WHERE jid = ?",
		deviceJID, phone, phone, pushName, pushName, AccountLoggedOut, AccountDisconnected, jid)
	return false, err
}

// SetAccountPushName caches the account's WhatsApp display name.
func (s *Store) SetAccountPushName(ctx context.Context, jid, name string) error {
	if name == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, "UPDATE accounts SET push_name = ? WHERE jid = ?", name, jid)
	return err
}

// SetAccountLabel renames an account.
func (s *Store) SetAccountLabel(ctx context.Context, jid, label string) error {
	return s.mustAffect(s.db.ExecContext(ctx, "UPDATE accounts SET label = ? WHERE jid = ?", label, jid))
}

// SetAccountEnabled turns an account on or off (off = galah does not connect it).
func (s *Store) SetAccountEnabled(ctx context.Context, jid string, enabled bool) error {
	return s.mustAffect(s.db.ExecContext(ctx, "UPDATE accounts SET enabled = ? WHERE jid = ?", b2i(enabled), jid))
}

// SetAccountStatus records a connection state change. "connected" also stamps
// last_connected_at; a non-empty reason replaces last_disconnect_reason.
func (s *Store) SetAccountStatus(ctx context.Context, jid, status, reason string) error {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, "UPDATE accounts SET status = ?, last_connected_at = CASE WHEN ? = ? THEN ? ELSE last_connected_at END, last_disconnect_reason = CASE WHEN ? <> '' THEN ? ELSE last_disconnect_reason END WHERE jid = ?",
		status, status, AccountConnected, now, reason, reason, jid)
	return err
}

// MarkAccountLoggedOut records that WhatsApp removed the account's device.
func (s *Store) MarkAccountLoggedOut(ctx context.Context, jid, reason string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE accounts SET status = ?, device_jid = '', last_disconnect_reason = ? WHERE jid = ?", AccountLoggedOut, reason, jid)
	return err
}

// DeleteAccount removes an account from the list. Its group settings stay, so pairing the
// same phone again restores them.
func (s *Store) DeleteAccount(ctx context.Context, jid string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM accounts WHERE jid = ?", jid)
	return err
}

// ---- health ----

// LastIngestAt is when the newest photo was stored (zero if none).
func (s *Store) LastIngestAt(ctx context.Context) time.Time {
	var t sql.NullInt64
	if err := s.db.QueryRowContext(ctx, "SELECT MAX(created_at) FROM photos").Scan(&t); err != nil || !t.Valid {
		return time.Time{}
	}
	return time.Unix(t.Int64, 0).UTC()
}

// FailedDownloadsSince counts not-downloaded records whose download first failed (expired,
// download error, gave up, could not be stored, unavailable) since t. It uses
// first_failed_at, which is set once, so an old record that is touched again (history
// sync, requeue, migration, reconciliation) or fails again after a requeue is not counted
// again.
func (s *Store) FailedDownloadsSince(ctx context.Context, t time.Time) int {
	var n int
	_ = s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM skipped_media WHERE first_failed_at >= ? AND reason IN (?, ?, ?, ?, ?)",
		t.Unix(), SkipExpired, SkipDownload, SkipGaveUp, SkipIngest, SkipUnavailable).Scan(&n)
	return n
}
