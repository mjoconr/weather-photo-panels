package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// PhotoCursor is a keyset position in the newest-first photo listing. Unlike an OFFSET it
// stays correct while photos are hidden or added, so "load more" never skips or repeats.
type PhotoCursor struct {
	Taken, Created int64
	ID             string
}

// String encodes the cursor for a URL query ("taken.created.id").
func (c PhotoCursor) String() string { return fmt.Sprintf("%d.%d.%s", c.Taken, c.Created, c.ID) }

// CursorOf returns the cursor that resumes the listing right after p.
func CursorOf(p Photo) PhotoCursor {
	return PhotoCursor{Taken: p.TakenAt.Unix(), Created: p.CreatedAt.Unix(), ID: p.ID}
}

// ParsePhotoCursor decodes PhotoCursor.String output.
func ParsePhotoCursor(s string) (PhotoCursor, bool) {
	parts := strings.SplitN(s, ".", 3)
	if len(parts) != 3 || parts[2] == "" || len(parts[2]) > 32 {
		return PhotoCursor{}, false
	}
	t, err1 := strconv.ParseInt(parts[0], 10, 64)
	c, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err1 != nil || err2 != nil {
		return PhotoCursor{}, false
	}
	return PhotoCursor{Taken: t, Created: c, ID: parts[2]}, true
}

// PhotoQuery narrows the admin photo listing.
type PhotoQuery struct {
	Filter    PhotoFilter // FilterVisible (default) or FilterHidden
	Frame     *Frame      // only photos on this frame
	ChatJID   string      // only photos with a source in this chat
	SenderKey string      // only photos with a source from this sender
}

// ListPhotosPage lists up to limit photos newest first, starting after cursor (nil = from
// the newest). more reports whether older photos remain.
func (s *Store) ListPhotosPage(ctx context.Context, q PhotoQuery, limit int, after *PhotoCursor) (list []Photo, more bool, err error) {
	if limit < 1 {
		limit = 1
	}
	hidden := 0
	if q.Filter == FilterHidden {
		hidden = 1
	}
	sql := `SELECT ` + photoCols + ` FROM photos p WHERE p.hidden = ?`
	args := []any{hidden}
	if q.Frame != nil {
		clause, a := selectClause(*q.Frame)
		sql += ` AND ` + clause
		args = append(args, a...)
	}
	if q.ChatJID != "" {
		sql += ` AND EXISTS (SELECT 1 FROM photo_sources s WHERE s.photo_id = p.id AND s.chat_jid = ?)`
		args = append(args, q.ChatJID)
	}
	if q.SenderKey != "" {
		sql += ` AND EXISTS (SELECT 1 FROM photo_sources s WHERE s.photo_id = p.id AND s.sender_key = ?)`
		args = append(args, q.SenderKey)
	}
	if after != nil {
		sql += ` AND (taken_at < ? OR (taken_at = ? AND created_at < ?) OR (taken_at = ? AND created_at = ? AND id < ?))`
		args = append(args, after.Taken, after.Taken, after.Created, after.Taken, after.Created, after.ID)
	}
	sql += ` ORDER BY taken_at DESC, created_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, sql, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		p, err := scanPhoto(rows)
		if err != nil {
			return nil, false, err
		}
		list = append(list, p)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(list) > limit {
		list, more = list[:limit], true
	}
	return list, more, nil
}
