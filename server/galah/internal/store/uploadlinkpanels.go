package store

import (
	"context"
)

// Which panels show the photos added through a phone upload link.
//
// A panel shows exactly one feed. Photos added through a link always go to the link's
// feed, so panels showing that feed show them anyway. A link can also name other panels:
// photos added through it are then also shown on the feed each of those panels shows,
// without changing what else those panels show.

const schemaUploadLinkPanels = `
CREATE TABLE IF NOT EXISTS upload_link_panels (
	link_id  TEXT NOT NULL REFERENCES upload_links(id) ON DELETE CASCADE,
	panel_id TEXT NOT NULL REFERENCES panel_tokens(id) ON DELETE CASCADE,
	PRIMARY KEY (link_id, panel_id)
);
`

func (s *Store) migrateUploadLinkPanels(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, schemaUploadLinkPanels)
	return err
}

// LinkPanels returns the panel ids a link's photos are also shown on.
func (s *Store) LinkPanels(ctx context.Context, linkID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT panel_id FROM upload_link_panels WHERE link_id = ?`, linkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SetLinkPanels replaces the panels a link's photos are also shown on.
func (s *Store) SetLinkPanels(ctx context.Context, linkID string, panelIDs []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM upload_link_panels WHERE link_id = ?`, linkID); err != nil {
		return err
	}
	for _, p := range panelIDs {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO upload_link_panels (link_id, panel_id)
			SELECT ?, id FROM panel_tokens WHERE id = ? AND revoked_at = 0`, linkID, p); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LinkPanelFeedIDs returns the feeds shown by the active panels a link's photos are also
// shown on.
func (s *Store) LinkPanelFeedIDs(ctx context.Context, linkID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT t.feed_id FROM upload_link_panels lp
		JOIN panel_tokens t ON t.id = lp.panel_id WHERE lp.link_id = ? AND t.revoked_at = 0`, linkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// FeedUploadPhotoIDs returns the visible photos on a feed that came from an upload.
func (s *Store) FeedUploadPhotoIDs(ctx context.Context, f Feed) ([]string, error) {
	clause, args := selectClause(f)
	rows, err := s.db.QueryContext(ctx, `SELECT p.id FROM photos p WHERE p.hidden = 0 AND p.source = 'upload' AND `+clause, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
