package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ---- watched groups, per account ----
//
// A group's settings (ticked, include forwarded) belong to one linked WhatsApp account:
// the same group seen through two accounts has two rows. A row whose account_jid is ""
// is a legacy row from before multi-account support; it applies to every account until it
// is adopted by the first account (see AdoptLegacyGroups).

// WatchedGroup is a WhatsApp group the listener may ingest from, as seen by one account.
type WatchedGroup struct {
	Account          string // linked account (user JID, no device part); "" = legacy, any account
	JID              string
	Name             string
	Enabled          bool
	IncludeForwarded bool // keep forwarded photos and videos of this group
}

const groupCols = "account_jid, jid, name, enabled, include_forwarded"

func scanGroup(sc interface{ Scan(...any) error }) (WatchedGroup, error) {
	var g WatchedGroup
	var en, inc int
	err := sc.Scan(&g.Account, &g.JID, &g.Name, &en, &inc)
	g.Enabled, g.IncludeForwarded = en != 0, inc != 0
	return g, err
}

func (s *Store) defaultInclude(ctx context.Context) int {
	if s.SkipForwarded(ctx) {
		return 0
	}
	return 1
}

// UpsertGroup inserts or updates the (account, group) row. The forwarded flag of a new row
// takes the default; an existing row keeps its own.
func (s *Store) UpsertGroup(ctx context.Context, g WatchedGroup) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO watched_groups (account_jid, jid, name, enabled, include_forwarded) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(account_jid, jid) DO UPDATE SET name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE watched_groups.name END,
                                            enabled = excluded.enabled`, g.Account, g.JID, g.Name, b2i(g.Enabled), s.defaultInclude(ctx))
	return err
}

// SetGroupName updates the cached name of a group on every account's row.
func (s *Store) SetGroupName(ctx context.Context, jid, name string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE watched_groups SET name = ? WHERE jid = ?", name, jid)
	return err
}

// Groups lists every known (account, group) row, sorted by name.
func (s *Store) Groups(ctx context.Context) ([]WatchedGroup, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+groupCols+" FROM watched_groups ORDER BY lower(name), jid, account_jid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WatchedGroup
	for rows.Next() {
		g, err := scanGroup(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Group returns one row for the group (an enabled, named one first), or ok=false if no
// account has ever seen it.
func (s *Store) Group(ctx context.Context, jid string) (WatchedGroup, bool, error) {
	g, err := scanGroup(s.db.QueryRowContext(ctx, "SELECT "+groupCols+" FROM watched_groups WHERE jid = ? ORDER BY enabled DESC, name = '', account_jid LIMIT 1", jid))
	if errors.Is(err, sql.ErrNoRows) {
		return WatchedGroup{}, false, nil
	}
	return g, err == nil, err
}

// GroupFor returns the account's own row for the group (or the legacy row).
func (s *Store) GroupFor(ctx context.Context, account, jid string) (WatchedGroup, bool, error) {
	g, err := scanGroup(s.db.QueryRowContext(ctx, "SELECT "+groupCols+" FROM watched_groups WHERE jid = ? AND account_jid IN (?, '') ORDER BY account_jid = '' LIMIT 1", jid, account))
	if errors.Is(err, sql.ErrNoRows) {
		return WatchedGroup{}, false, nil
	}
	return g, err == nil, err
}

// GroupEnabled reports whether jid is ticked for at least one account. The download
// queues (history backfill, video archive) use this.
func (s *Store) GroupEnabled(ctx context.Context, jid string) bool {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM watched_groups WHERE jid = ? AND enabled = 1", jid).Scan(&n)
	return err == nil && n > 0
}

// GroupEnabledFor reports whether the account has ticked jid. Live messages and history
// syncs are only processed for chats ticked on the account that received them.
func (s *Store) GroupEnabledFor(ctx context.Context, account, jid string) bool {
	g, ok, err := s.GroupFor(ctx, account, jid)
	return err == nil && ok && g.Enabled
}

// IncludeForwarded reports whether forwarded media of the group is kept by any account
// that has it ticked; for a group nobody ticked it follows the default.
func (s *Store) IncludeForwarded(ctx context.Context, jid string) bool {
	return s.IncludeForwardedFor(ctx, "", jid)
}

// IncludeForwardedFor reports the account's forwarded setting for a group. account ""
// means "any account that has the group ticked". A group without a row follows the
// default for newly ticked groups.
func (s *Store) IncludeForwardedFor(ctx context.Context, account, jid string) bool {
	if account != "" {
		if g, ok, err := s.GroupFor(ctx, account, jid); err == nil && ok {
			return g.IncludeForwarded
		}
		return !s.SkipForwarded(ctx)
	}
	var rows, inc int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(SUM(include_forwarded), 0) FROM watched_groups WHERE jid = ? AND enabled = 1", jid).Scan(&rows, &inc); err == nil && rows > 0 {
		return inc > 0
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(SUM(include_forwarded), 0) FROM watched_groups WHERE jid = ?", jid).Scan(&rows, &inc); err == nil && rows > 0 {
		return inc > 0
	}
	return !s.SkipForwarded(ctx)
}

// SetIncludeForwarded sets the flag on every account's row for the group (creating a
// legacy row if the group has none). The admin uses SetIncludeForwardedFor.
func (s *Store) SetIncludeForwarded(ctx context.Context, jid string, include bool) error {
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM watched_groups WHERE jid = ?", jid).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return s.SetIncludeForwardedFor(ctx, "", jid, include)
	}
	_, err := s.db.ExecContext(ctx, "UPDATE watched_groups SET include_forwarded = ? WHERE jid = ?", b2i(include), jid)
	return err
}

// SetIncludeForwardedFor sets one account's flag for a group, creating an unticked row if
// needed.
func (s *Store) SetIncludeForwardedFor(ctx context.Context, account, jid string, include bool) error {
	if _, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO watched_groups (account_jid, jid, name, enabled, include_forwarded) VALUES (?, ?, '', 0, ?)",
		account, jid, s.defaultInclude(ctx)); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, "UPDATE watched_groups SET include_forwarded = ? WHERE account_jid = ? AND jid = ?", b2i(include), account, jid)
	return err
}

// AdoptLegacyGroups moves the legacy (account "") rows to the given account, keeping their
// settings. Rows the account already has win. Returns how many rows moved.
func (s *Store) AdoptLegacyGroups(ctx context.Context, account string) (int64, error) {
	if account == "" {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx, "UPDATE OR IGNORE watched_groups SET account_jid = ? WHERE account_jid = ''", account)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	_, err = s.db.ExecContext(ctx, "DELETE FROM watched_groups WHERE account_jid = '' AND jid IN (SELECT jid FROM watched_groups WHERE account_jid = ?)", account)
	return n, err
}

// ---- migrations ----

// hasColumn reports whether a table has a column.
func (s *Store) hasColumn(ctx context.Context, table, col string) (bool, error) {
	rows, err := s.db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == col {
			return true, nil
		}
	}
	return false, rows.Err()
}

// migrateForwarded adds watched_groups.include_forwarded once and seeds every existing
// group from the old global skip_forwarded setting, so behaviour does not change.
func (s *Store) migrateForwarded(ctx context.Context) error {
	has, err := s.hasColumn(ctx, "watched_groups", "include_forwarded")
	if err != nil || has {
		return err
	}
	if err := s.addColumn(ctx, "watched_groups", "include_forwarded", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE watched_groups SET include_forwarded = ?", s.defaultInclude(ctx))
	return err
}

// migrateGroupAccounts rebuilds watched_groups keyed by (account_jid, jid), in one
// transaction. Existing rows become legacy rows (account ""), which keep working for every
// account and are adopted by the first account when WhatsApp starts.
func (s *Store) migrateGroupAccounts(ctx context.Context) error {
	has, err := s.hasColumn(ctx, "watched_groups", "account_jid")
	if err != nil || has {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		"CREATE TABLE watched_groups_new (account_jid TEXT NOT NULL DEFAULT '', jid TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 0, include_forwarded INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (account_jid, jid))",
		"INSERT INTO watched_groups_new (account_jid, jid, name, enabled, include_forwarded) SELECT '', jid, name, enabled, include_forwarded FROM watched_groups",
		"DROP TABLE watched_groups",
		"ALTER TABLE watched_groups_new RENAME TO watched_groups",
		"CREATE INDEX IF NOT EXISTS watched_groups_jid_idx ON watched_groups (jid, enabled)",
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("%.40s: %w", q, err)
		}
	}
	return tx.Commit()
}
