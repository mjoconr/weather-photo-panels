package web

import (
	"context"
	"encoding/json"
	"image/color"
	"strings"
	"testing"

	"github.com/mjoconr/galah/internal/photos"
)

// The frame-token photo list carries each weather photo's condition and
// daypart tags, and leaves them out for untagged photos (older panels ignore
// the extra fields).
func TestPhotosJSONIncludesConditionAndDaypart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tagged, err := e.in.Ingest(ctx, testJPEG(t, 1200, 700, color.RGBA{10, 20, 30, 255}), photos.Meta{Source: "upload"})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := e.in.Ingest(ctx, testJPEG(t, 1200, 700, color.RGBA{200, 180, 30, 255}), photos.Meta{Source: "upload"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetPhotoTags(ctx, tagged.ID, "partly_cloudy", "dusk"); err != nil {
		t.Fatal(err)
	}
	rec := e.api("/api/v1/photos.json")
	if rec.Code != 200 {
		t.Fatalf("photos.json => %d", rec.Code)
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, item := range raw["photos"].([]any) {
		p := item.(map[string]any)
		id, _ := p["id"].(string)
		seen[id] = true
		switch id {
		case tagged.ID:
			if p["condition"] != "partly_cloudy" || p["daypart"] != "dusk" {
				t.Errorf("tagged photo: condition=%v daypart=%v", p["condition"], p["daypart"])
			}
		case plain.ID:
			if _, ok := p["condition"]; ok {
				t.Errorf("untagged photo has condition: %v", p["condition"])
			}
			if _, ok := p["daypart"]; ok {
				t.Errorf("untagged photo has daypart: %v", p["daypart"])
			}
			for _, k := range []string{"id", "url", "sender", "caption", "group", "taken_at", "sha256", "bytes"} {
				if _, ok := p[k]; !ok {
					t.Errorf("untagged photo lost field %q", k)
				}
			}
		}
	}
	if !seen[tagged.ID] || !seen[plain.ID] {
		t.Fatalf("photos missing from list: %s", strings.TrimSpace(rec.Body.String()))
	}
}
