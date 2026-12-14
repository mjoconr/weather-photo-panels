package web

import (
	"context"
	"strings"
	"testing"

	"github.com/mjoconr/galah/internal/store"
)

func TestNotDownloadedShowsDuplicateLabelAndHidesResolvedByDefault(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	g := "111@g.us"
	_ = e.st.UpsertGroup(ctx, store.WatchedGroup{JID: g, Name: "Post2Galah", Enabled: true})
	for _, id := range []string{"DUPV", "OPENI"} {
		typ := store.MediaImage
		if id == "DUPV" {
			typ = store.MediaVideo
		}
		if err := e.st.RecordSkipped(ctx, store.Skipped{ChatJID: g, MsgID: id, MediaType: typ, Reason: store.SkipForwarded, Media: []byte("k")}); err != nil {
			t.Fatal(err)
		}
	}
	_ = e.st.MarkSkippedDuplicate(ctx, g, "DUPV")
	page := e.do("GET", "/admin/not-downloaded", nil, nil).Body.String()
	if strings.Contains(page, "DUPV") || !strings.Contains(page, "OPENI") {
		t.Errorf("default view must show only unresolved records")
	}
	dup := e.do("GET", "/admin/not-downloaded?state=duplicate", nil, nil).Body.String()
	if !strings.Contains(dup, "DUPV") || !strings.Contains(dup, "Already saved (duplicate)") {
		t.Errorf("duplicate filter should list the record with its label")
	}
	all := e.do("GET", "/admin/not-downloaded?state=all", nil, nil).Body.String()
	if !strings.Contains(all, "DUPV") || !strings.Contains(all, "Already saved (duplicate)") || !strings.Contains(all, `<option value="duplicate"`) {
		t.Errorf("everything view should show duplicates with a label and offer the filter")
	}
	if c, _ := e.st.SkippedCounts(ctx); c[g] != 1 {
		t.Errorf("count %d want 1", c[g])
	}
}
