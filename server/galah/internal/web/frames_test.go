package web

import (
	"bytes"
	"context"
	"encoding/json"
	"image/color"
	"mime/multipart"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mjoconr/galah/internal/store"
)

func addPhoto(t *testing.T, e *env, id, chat, senderJID, sender string) {
	t.Helper()
	err := e.st.InsertPhoto(context.Background(), store.Photo{
		ID: id, MsgID: "m" + id, OrigSHA256: "o" + id, SHA256: "r" + id, Source: "whatsapp", Sender: sender, SenderJID: senderJID,
		GroupJID: chat, GroupName: "Chat " + chat, TakenAt: time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	// the API serves rendered files, so give each photo a real one
	if err := writeAtomicForTest(e.in.RenderedPath(id), testJPEG(t, 80, 128, colorRed)); err != nil {
		t.Fatal(err)
	}
}

func (e *env) apiAs(token, path string) (int, []byte) {
	rec := e.do("GET", path, nil, map[string]string{"Authorization": "Bearer " + token})
	return rec.Code, rec.Body.Bytes()
}

func apiIDs(t *testing.T, body []byte) map[string]bool {
	t.Helper()
	var r APIResponse
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, p := range r.Photos {
		out[p.ID] = true
	}
	return out
}

const (
	gFam  = "111-1@g.us"
	gKids = "222-2@g.us"
)

func TestEachFrameSeesOnlyItsOwnPhotos(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	addPhoto(t, e, "00000000000000a1", gFam, "ann@lid", "Ann")
	addPhoto(t, e, "00000000000000a2", gFam, "bob@lid", "Bob")
	addPhoto(t, e, "00000000000000a3", gKids, "ann@lid", "Ann")

	// the original token is the first frame: sees everything, exactly as before frames existed
	code, body := e.apiAs(e.token, "/api/v1/photos.json")
	if code != 200 || len(apiIDs(t, body)) != 3 {
		t.Fatalf("legacy token: %d %v", code, apiIDs(t, body))
	}

	sis, _ := e.st.CreateFrame(ctx, "Sister-in-law")
	if code, body := e.apiAs(sis.Token, "/api/v1/photos.json"); code != 200 || len(apiIDs(t, body)) != 0 {
		t.Fatalf("new frame starts empty: %d %v", code, apiIDs(t, body))
	}
	_ = e.st.SetFrameRules(ctx, sis.ID, false, false, []string{gKids, gFam}, []string{"ann@lid"})
	got := apiIDs(t, mustBody(e.apiAs(sis.Token, "/api/v1/photos.json")))
	if len(got) != 2 || !got["00000000000000a1"] || !got["00000000000000a3"] {
		t.Fatalf("sister frame: %v", got)
	}
	// image fetch is per frame too
	if code, _ := e.apiAs(sis.Token, "/api/v1/photos/00000000000000a1.jpg"); code != 200 {
		t.Errorf("own photo => %d", code)
	}
	if code, _ := e.apiAs(sis.Token, "/api/v1/photos/00000000000000a2.jpg"); code != 404 {
		t.Errorf("another frame's photo => %d, want 404", code)
	}
	if code, _ := e.apiAs(e.token, "/api/v1/photos/00000000000000a2.jpg"); code != 200 {
		t.Errorf("first frame => %d", code)
	}
	// tokens: unknown / empty / cross-use
	if code, _ := e.apiAs("nope", "/api/v1/photos.json"); code != 401 {
		t.Errorf("bad token => %d", code)
	}
	if rec := e.do("GET", "/api/v1/photos.json", nil, nil); rec.Code != 401 {
		t.Errorf("no token => %d", rec.Code)
	}
	// global hide removes the photo from every frame
	e.post("/admin/photos/00000000000000a1/hide", url.Values{})
	for name, tok := range map[string]string{"first": e.token, "sister": sis.Token} {
		if apiIDs(t, mustBody(e.apiAs(tok, "/api/v1/photos.json")))["00000000000000a1"] {
			t.Errorf("hidden photo still on %s frame", name)
		}
		if code, _ := e.apiAs(tok, "/api/v1/photos/00000000000000a1.jpg"); code != 404 {
			t.Errorf("hidden photo file on %s frame => %d", name, code)
		}
	}
}

func mustBody(_ int, b []byte) []byte { return b }

func TestFramesAdminPages(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	addPhoto(t, e, "00000000000000b1", gFam, "ann@lid", "Ann")
	_ = e.st.UpsertGroup(ctx, store.WatchedGroup{JID: gFam, Name: "Family", Enabled: true})
	first, _ := e.st.FirstFrame(ctx)

	list := e.do("GET", "/admin/frames", nil, nil)
	if list.Code != 200 || !strings.Contains(list.Body.String(), "Main frame") || !strings.Contains(list.Body.String(), "All ticked groups") {
		t.Fatalf("frames list: %d %s", list.Code, list.Body)
	}
	// the first (migrated) frame defaults to all ticked groups
	page := e.do("GET", "/admin/frames/"+first.ID, nil, nil).Body.String()
	if !strings.Contains(page, "All ticked groups (including ones added later)") || !strings.Contains(page, "name=\"all_groups\" value=\"1\" checked") {
		t.Errorf("first frame should default to all groups:\n%s", page)
	}
	if !strings.Contains(page, e.token) || !strings.Contains(page, "ann@lid") {
		t.Error("frame page should show its token and the senders seen in ticked groups")
	}
	if e.do("GET", "/admin/frames/doesnotexist", nil, nil).Code != 404 {
		t.Error("unknown frame should 404")
	}

	// add, rename, rules, token, delete
	rec := e.post("/admin/frames", url.Values{"name": {"Grandma"}})
	loc := rec.Header().Get("Location")
	if rec.Code != 303 || !strings.HasPrefix(loc, "/admin/frames/") {
		t.Fatalf("add => %d %q", rec.Code, loc)
	}
	frames, _ := e.st.Frames(ctx)
	if len(frames) != 2 || frames[1].Name != "Grandma" || frames[1].AllGroups {
		t.Fatalf("frames: %+v", frames)
	}
	g := frames[1]
	if rec := e.post("/admin/frames/"+g.ID+"/rename", url.Values{"name": {"Nan"}}); rec.Code != 303 {
		t.Fatalf("rename => %d", rec.Code)
	}
	if rec := e.post("/admin/frames/"+g.ID+"/rules", url.Values{"chat": {gFam}, "sender": {"ann@lid"}, "uploads": {"1"}}); rec.Code != 303 {
		t.Fatalf("rules => %d", rec.Code)
	}
	g, _, _ = e.st.Frame(ctx, g.ID)
	if g.Name != "Nan" || g.AllGroups || !g.IncludeUploads || len(g.Chats) != 1 || len(g.Senders) != 1 {
		t.Fatalf("saved rules: %+v", g)
	}
	old := g.Token
	e.post("/admin/frames/"+g.ID+"/token", url.Values{})
	g2, _, _ := e.st.Frame(ctx, g.ID)
	if g2.Token == old {
		t.Error("token not regenerated")
	}
	if code, _ := e.apiAs(old, "/api/v1/photos.json"); code != 401 {
		t.Errorf("old frame token => %d", code)
	}
	if rec := e.post("/admin/frames/"+g.ID+"/delete", url.Values{}); rec.Code != 303 {
		t.Fatalf("delete => %d", rec.Code)
	}
	if code, _ := e.apiAs(g2.Token, "/api/v1/photos.json"); code != 401 {
		t.Errorf("deleted frame token => %d", code)
	}
	// the last frame cannot be deleted
	if rec := e.post("/admin/frames/"+first.ID+"/delete", url.Values{}); rec.Code != 303 || !strings.Contains(rec.Header().Get("Location"), "last") {
		t.Errorf("delete last => %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if n, _ := e.st.Frames(ctx); len(n) != 1 {
		t.Error("last frame deleted")
	}
	// all POSTs are origin-checked
	for _, p := range []string{"/admin/frames", "/admin/frames/" + first.ID + "/rules", "/admin/frames/" + first.ID + "/token", "/admin/frames/" + first.ID + "/delete"} {
		rec := e.do("POST", p, nil, map[string]string{"Sec-Fetch-Site": "cross-site", "Content-Type": "application/x-www-form-urlencoded"})
		if rec.Code != 403 {
			t.Errorf("%s cross-site => %d", p, rec.Code)
		}
	}
}

func TestPhotoInfoAndFrameToggleViaFetch(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	addPhoto(t, e, "00000000000000c1", gFam, "ann@lid", "Ann")
	_, _ = e.st.AddSource(ctx, "00000000000000c1", store.Source{ChatJID: gKids, ChatType: store.ChatGroup, ChatName: "Kids", SenderName: "Bob", SenderJID: "bob@lid", MsgID: "x9", AccountJID: "acct"})
	other, _ := e.st.CreateFrame(ctx, "Other")

	rec := e.do("GET", "/admin/photos/00000000000000c1/info", nil, map[string]string{"Accept": "application/json"})
	var info photoInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || rec.Code != 200 || !info.OK {
		t.Fatalf("info => %d %s", rec.Code, rec.Body)
	}
	if len(info.Sources) != 2 || info.Sources[1].Chat != "Kids" || info.Sources[1].Account != "acct" {
		t.Errorf("sources: %+v", info.Sources)
	}
	if len(info.Frames) != 2 || !info.Frames[0].Shown || info.Frames[1].Shown {
		t.Errorf("frames: %+v", info.Frames)
	}
	if e.do("GET", "/admin/photos/zzzz/info", nil, nil).Code != 404 {
		t.Error("bad id")
	}

	// fetch toggle: 200 JSON, then the frame API reflects it
	rec = e.do("POST", "/admin/photos/00000000000000c1/frames", []byte("frame="+other.ID+"&shown=1"), jsonHdr)
	if rec.Code != 200 {
		t.Fatalf("toggle => %d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || !info.Frames[1].Shown || info.Frames[1].Override != "always" {
		t.Errorf("after toggle: %+v", info.Frames)
	}
	if !apiIDs(t, mustBody(e.apiAs(other.Token, "/api/v1/photos.json")))["00000000000000c1"] {
		t.Error("frame should now show the photo")
	}
	// switch it off on the first frame (rule matched -> "never" override)
	first, _ := e.st.FirstFrame(ctx)
	e.do("POST", "/admin/photos/00000000000000c1/frames", []byte("frame="+first.ID+"&shown=0"), jsonHdr)
	if apiIDs(t, mustBody(e.apiAs(e.token, "/api/v1/photos.json")))["00000000000000c1"] {
		t.Error("photo should be off the first frame")
	}
	// cross-site is refused and unknown frame is a clean error
	bad := map[string]string{"Accept": "application/json", "Content-Type": "application/x-www-form-urlencoded", "Sec-Fetch-Site": "cross-site", "Origin": "https://galah.example.com"}
	if rec := e.do("POST", "/admin/photos/00000000000000c1/frames", []byte("frame="+other.ID+"&shown=0"), bad); rec.Code != 403 {
		t.Errorf("cross-site toggle => %d", rec.Code)
	}
	if rec := e.do("POST", "/admin/photos/00000000000000c1/frames", []byte("frame=nope&shown=1"), jsonHdr); rec.Code != 404 {
		t.Errorf("unknown frame => %d", rec.Code)
	}
}

func TestPhotosViewFiltersByFrameGroupAndSender(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	addPhoto(t, e, "00000000000000d1", gFam, "ann@lid", "Ann")
	addPhoto(t, e, "00000000000000d2", gFam, "bob@lid", "Bob")
	addPhoto(t, e, "00000000000000d3", gKids, "ann@lid", "Ann")
	f, _ := e.st.CreateFrame(ctx, "Kids only")
	_ = e.st.SetFrameRules(ctx, f.ID, false, false, []string{gKids}, nil)
	has := func(q string, ids ...string) {
		t.Helper()
		page := e.do("GET", "/admin/photos?"+q, nil, nil).Body.String()
		for _, id := range []string{"d1", "d2", "d3"} {
			want := false
			for _, w := range ids {
				if w == id {
					want = true
				}
			}
			if got := strings.Contains(page, "id=\"p-00000000000000"+id+"\""); got != want {
				t.Errorf("?%s: photo %s present=%v want %v", q, id, got, want)
			}
		}
	}
	has("", "d1", "d2", "d3")
	has("frame="+f.ID, "d3")
	has("group="+url.QueryEscape(gFam), "d1", "d2")
	has("sender="+url.QueryEscape("ann@lid"), "d1", "d3")
	has("group="+url.QueryEscape(gFam)+"&sender="+url.QueryEscape("ann@lid"), "d1")
	has("frame=bogus", "d1", "d2", "d3") // an unknown frame is ignored
	// the filter survives "Load more"
	n := photosPageSize + 3
	for i := 0; i < n; i++ {
		addPhoto(t, e, "00000000000e"+strings.Repeat("0", 4-len(itoa(i)))+itoa(i), gKids, "cy@lid", "Cy")
	}
	page := e.do("GET", "/admin/photos?frame="+f.ID, nil, nil).Body.String()
	m := regexpMore.FindStringSubmatch(page)
	if m == nil || !strings.Contains(m[1], "frame="+f.ID) {
		t.Errorf("load-more link lost the filter: %v", m)
	}
}

func TestDuplicatesViewKeepAndMerge(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	addPhoto(t, e, "00000000000000e1", gFam, "ann@lid", "Ann")
	addPhoto(t, e, "00000000000000e2", gKids, "bob@lid", "Bob")
	addPhoto(t, e, "00000000000000e3", gKids, "bob@lid", "Bob")
	_ = e.st.FlagPossibleDup(ctx, "00000000000000e2", "00000000000000e1", 7)
	_ = e.st.FlagPossibleDup(ctx, "00000000000000e3", "00000000000000e1", 9)
	page := e.do("GET", "/admin/duplicates", nil, nil).Body.String()
	if !strings.Contains(page, "id=\"p-00000000000000e2\"") || !strings.Contains(page, "id=\"p-00000000000000e3\"") || !strings.Contains(page, "difference 7 of 64") {
		t.Fatalf("duplicates page:\n%s", page)
	}
	if !strings.Contains(e.do("GET", "/admin/photos", nil, nil).Body.String(), `data-count="dups">2<`) {
		t.Error("sidebar badge should count the pairs")
	}
	// fetch: keep both
	rec := e.do("POST", "/admin/duplicates/keep", []byte("id=00000000000000e3"), jsonHdr)
	var res actionResult
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &res) != nil || !res.OK || res.Counts.Dups != 1 {
		t.Fatalf("keep => %d %s", rec.Code, rec.Body)
	}
	// fetch: merge e2 into e1 (hide e2, e1 gains its source)
	rec = e.do("POST", "/admin/duplicates/merge", []byte("keep=00000000000000e1&drop=00000000000000e2"), jsonHdr)
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &res) != nil || res.Counts.Dups != 0 || res.Counts.Hidden != 1 {
		t.Fatalf("merge => %d %s", rec.Code, rec.Body)
	}
	if srcs, _ := e.st.Sources(ctx, "00000000000000e1"); len(srcs) != 2 {
		t.Errorf("kept photo sources: %d", len(srcs))
	}
	if p, _ := e.st.Photo(ctx, "00000000000000e2"); !p.Hidden {
		t.Error("dropped copy should be hidden")
	}
	// refused cross-site, and bad ids are clean errors
	bad := map[string]string{"Accept": "application/json", "Content-Type": "application/x-www-form-urlencoded", "Sec-Fetch-Site": "cross-site"}
	for _, p := range []string{"/admin/duplicates/keep", "/admin/duplicates/merge"} {
		if rec := e.do("POST", p, []byte("id=00000000000000e3&keep=00000000000000e3&drop=00000000000000e1"), bad); rec.Code != 403 {
			t.Errorf("%s cross-site => %d", p, rec.Code)
		}
	}
	if rec := e.do("POST", "/admin/duplicates/merge", []byte("keep=zz&drop=yy"), jsonHdr); rec.Code != 404 {
		t.Errorf("bad ids => %d", rec.Code)
	}
	// no-JS variant redirects back to the view
	form := map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://galah.example.com"}
	if rec := e.do("POST", "/admin/duplicates/keep", []byte("id=00000000000000e3"), form); rec.Code != 303 || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/duplicates") {
		t.Errorf("no-JS keep => %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestUploadCanBeAssignedToFrames(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	other, _ := e.st.CreateFrame(ctx, "Other")
	first, _ := e.st.FirstFrame(ctx)
	page := e.do("GET", "/admin/upload", nil, nil).Body.String()
	if !strings.Contains(page, "Other") || !strings.Contains(page, "name=\"frame\" value=\""+first.ID+"\" checked") {
		t.Errorf("upload page should list frames, ticking those that take uploads:\n%s", page)
	}
	// only "Other" ticked: the first frame (which takes uploads by rule) is switched off for this photo
	rec := e.uploadTo(testJPEG(t, 90, 140, colorRed), map[string]string{"frames_set": "1", "frame": other.ID})
	if rec.Code != 303 {
		t.Fatalf("upload => %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Location"), "Added+1") {
		t.Fatalf("upload not added: %q", rec.Header().Get("Location"))
	}
	if got := apiIDs(t, mustBody(e.apiAs(e.token, "/api/v1/photos.json"))); len(got) != 0 {
		t.Errorf("first frame should not show it: %v", got)
	}
	if got := apiIDs(t, mustBody(e.apiAs(other.Token, "/api/v1/photos.json"))); len(got) != 1 {
		t.Errorf("other frame should show it: %v", got)
	}
}

var (
	colorRed   = color.RGBA{200, 30, 30, 255}
	regexpMore = regexp.MustCompile(`data-more href="([^"]+)"`)
)

func itoa(n int) string { return strconv.Itoa(n) }

func writeAtomicForTest(path string, data []byte) error { return os.WriteFile(path, data, 0o640) }

// uploadTo posts a multipart upload with extra form fields (values may repeat via "frame").
func (e *env) uploadTo(data []byte, fields map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	fw, _ := mw.CreateFormFile("photo", "x.jpg")
	_, _ = fw.Write(data)
	mw.Close()
	return e.do("POST", "/admin/upload", buf.Bytes(), map[string]string{
		"Content-Type": mw.FormDataContentType(), "Origin": "https://galah.example.com"})
}
