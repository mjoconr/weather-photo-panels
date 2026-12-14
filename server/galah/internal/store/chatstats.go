package store

import (
	"context"
	"time"
)

// ChatStats summarises the photos held from one chat, live and backfilled.
type ChatStats struct {
	Photos     int       // distinct stored photos that came from this chat
	Hidden     int       // of those, hidden in /admin
	Duplicates int       // extra messages from this chat that matched a photo already held
	LastPhoto  time.Time // when the newest photo from this chat was sent (zero = none)
	LastStored time.Time // when galah last stored a photo from this chat
}

// ChatPhotoStats returns ChatStats for every chat that has photos.
func (s *Store) ChatPhotoStats(ctx context.Context) (map[string]ChatStats, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT s.chat_jid, COUNT(DISTINCT s.photo_id), COUNT(*) - COUNT(DISTINCT s.photo_id), "+
		"COUNT(DISTINCT CASE WHEN p.hidden = 1 THEN s.photo_id END), COALESCE(MAX(s.taken_at), 0), COALESCE(MAX(s.created_at), 0) "+
		"FROM photo_sources s JOIN photos p ON p.id = s.photo_id WHERE s.chat_type <> 'upload' AND s.chat_jid <> '' GROUP BY s.chat_jid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ChatStats{}
	for rows.Next() {
		var j string
		var c ChatStats
		var last, stored int64
		if err := rows.Scan(&j, &c.Photos, &c.Duplicates, &c.Hidden, &last, &stored); err != nil {
			return nil, err
		}
		if last > 0 {
			c.LastPhoto = time.Unix(last, 0)
		}
		if stored > 0 {
			c.LastStored = time.Unix(stored, 0)
		}
		out[j] = c
	}
	return out, rows.Err()
}
