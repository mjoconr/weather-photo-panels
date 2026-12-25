package web

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mjoconr/galah/internal/store"
)

func TestPhotoLabelsOnFrameAndPhotosPage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id := "00000000000000c1"
	err := e.st.InsertPhoto(ctx, store.Photo{ID: id, MsgID: "m1", OrigSHA256: "o1", SHA256: "r1", Source: "whatsapp",
		Sender: "Alex", Caption: "forwarded comment", GroupJID: gFam, GroupName: "Family",
		TakenAt: time.Date(2026, 2, 12, 3, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.MarkPhotoForwarded(ctx, id); err != nil {
		t.Fatal(err)
	}
	rec := e.post("/admin/labels", url.Values{"name": {"Sam"}, "birth_date": {"2026-01-01"}, "show_on_frame": {"1"}})
	if rec.Code != 303 {
		t.Fatalf("create label: %d %s", rec.Code, rec.Body)
	}
	labels, _ := e.st.ListPhotoLabels(ctx)
	if len(labels) != 1 || labels[0].Name != "Sam" {
		t.Fatalf("labels %+v", labels)
	}
	lid := strconv.FormatInt(labels[0].ID, 10)

	rec = e.post("/admin/photos/"+id+"/meta", url.Values{"label_id": {lid}, "description": {"First smile"}, "sender": {"Robin"}, "taken_date": {"2026-02-12"}})
	if rec.Code != 303 {
		t.Fatalf("save meta: %d %s", rec.Code, rec.Body)
	}
	js := e.photosJSON()
	if len(js.Photos) != 1 || js.Photos[0].Caption != "Sam aged 6 weeks \u2014 First smile" || js.Photos[0].Sender != "Robin" {
		t.Fatalf("feed: %+v", js.Photos)
	}

	page := e.do("GET", "/admin/photos", nil, nil).Body.String()
	for _, want := range []string{"Manage labels", "name=\"label\"", "Sam aged 6 weeks", "Forwarded", "id=\"m-label\"", "Robin"} {
		if !strings.Contains(page, want) {
			t.Errorf("photos page missing %q", want)
		}
	}
	filtered := e.do("GET", "/admin/photos?label=none", nil, nil).Body.String()
	if strings.Contains(filtered, "p-"+id) {
		t.Error("label=none still shows the labelled photo")
	}
	filtered = e.do("GET", "/admin/photos?label="+lid, nil, nil).Body.String()
	if !strings.Contains(filtered, "p-"+id) {
		t.Error("label filter hides the labelled photo")
	}

	// JSON save that clears the description
	rec = e.do("POST", "/admin/photos/"+id+"/meta", []byte(url.Values{"label_id": {lid}, "description": {""}, "sender": {"Robin"}}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json", "Origin": "https://galah.example.com", "Sec-Fetch-Site": "same-origin"})
	var m metaEditJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil || !m.OK {
		t.Fatalf("json save: %d %s %v", rec.Code, rec.Body, err)
	}
	if m.FrameCaption != "Sam aged 6 weeks" || !m.Forwarded {
		t.Fatalf("json meta %+v", m)
	}

	rec = e.post("/admin/labels/"+lid+"/delete", nil)
	if rec.Code != 303 {
		t.Fatalf("delete: %d", rec.Code)
	}
	js = e.photosJSON()
	if js.Photos[0].Caption != "" || js.Photos[0].Sender != "Robin" {
		t.Fatalf("after delete: %+v", js.Photos[0])
	}
}
