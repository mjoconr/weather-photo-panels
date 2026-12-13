package store

import (
	"context"
	"strings"
)

// SourceCounts returns how many sources each of the given photos has.
func (s *Store) SourceCounts(ctx context.Context, ids []string) (map[string]int, error) {
	out := map[string]int{}
	for len(ids) > 0 {
		n := min(len(ids), 400)
		chunk := ids[:n]
		ids = ids[n:]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx, `SELECT photo_id, COUNT(*) FROM photo_sources WHERE photo_id IN (`+strings.TrimSuffix(strings.Repeat("?,", n), ",")+`) GROUP BY photo_id`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			var c int
			if err := rows.Scan(&id, &c); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = c
		}
		rows.Close()
	}
	return out, nil
}
