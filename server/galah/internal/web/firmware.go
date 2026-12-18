package web

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/mjoconr/galah/internal/store"
)

// Over-the-air firmware updates for the weather panels.
//
//	GET  /api/v1/firmware/{board}/latest?channel=stable&current=<ver>&slot=ota_0&state=valid&device=<id>
//	     bearer feed token. 200 with the newest image's manifest, or 204 when the board has
//	     none. The query is the panel's report and is kept for /admin/firmware.
//	GET  /api/v1/firmware/{board}/{id}.bin   bearer feed token. The image itself.
//	     /admin/firmware                     upload, promote, delete; devices' last reports.
const pathFirmware = "/admin/firmware"

// maxFirmwareBytes is the largest image accepted (the panels' app slots are 6 MiB).
const maxFirmwareBytes = 6 << 20

var (
	boardRe   = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	deviceRe  = regexp.MustCompile(`^[0-9a-fA-F:]{0,32}$`)
	reportRe  = regexp.MustCompile(`^[0-9A-Za-z._+:-]{0,40}$`)
	firmFileR = regexp.MustCompile(`^([0-9]{1,18})[.]bin$`)
)

// FirmwareBoards are the boards galah knows, with the ESP chip id their images must carry
// (esp_chip_id_t in the image header).
var FirmwareBoards = []struct {
	ID, Label string
	Chip      int
}{
	{"jc1060p470", "7-inch JC1060P470C (ESP32-P4)", 18},
	{"jc8012p4a1", "10.1-inch JC8012P4A1C (ESP32-P4)", 18},
	{"jc4827w543", "4.3-inch JC4827W543 (ESP32-S3)", 9},
}

func boardChip(board string) (int, bool) {
	for _, b := range FirmwareBoards {
		if b.ID == board {
			return b.Chip, true
		}
	}
	return 0, false
}

// AppImage is what galah reads from an ESP-IDF app image.
type AppImage struct {
	Chip    int
	Version string
	Project string
}

// ParseAppImage checks an ESP-IDF application image: the 0xE9 image magic, the chip id
// and the esp_app_desc_t (magic 0xABCD5432) that starts the first segment.
func ParseAppImage(b []byte) (AppImage, error) {
	const descOff = 24 + 8 // image header, then the first segment header
	if len(b) < descOff+256 || b[0] != 0xE9 {
		return AppImage{}, errors.New("not an ESP-IDF app image (.bin)")
	}
	if binary.LittleEndian.Uint32(b[descOff:]) != 0xABCD5432 {
		return AppImage{}, errors.New("no app description in the image (is this the app .bin, not the bootloader?)")
	}
	cstr := func(p []byte) string {
		if i := bytes.IndexByte(p, 0); i >= 0 {
			p = p[:i]
		}
		return strings.TrimSpace(string(p))
	}
	img := AppImage{
		Chip:    int(binary.LittleEndian.Uint16(b[12:])),
		Version: cstr(b[descOff+16 : descOff+48]),
		Project: cstr(b[descOff+48 : descOff+80]),
	}
	if !reportRe.MatchString(img.Version) || img.Version == "" {
		return AppImage{}, fmt.Errorf("unusable version %q in the image", img.Version)
	}
	return img, nil
}

// FirmwareManifest is the body of GET /api/v1/firmware/{board}/latest.
type FirmwareManifest struct {
	Schema    int    `json:"schema"`
	Board     string `json:"board"`
	Channel   string `json:"channel"`
	Version   string `json:"version"`
	URL       string `json:"url"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	CreatedAt string `json:"created_at"`
}

func (s *Server) apiFirmwareLatest(w http.ResponseWriter, r *http.Request, f store.Feed) {
	board := r.PathValue("board")
	if _, ok := boardChip(board); !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown board"})
		return
	}
	q := r.URL.Query()
	channel := q.Get("channel")
	if channel == "" {
		channel = store.ChannelStable
	}
	if !store.ValidChannel(channel) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown channel"})
		return
	}
	clean := func(v string, re *regexp.Regexp) string {
		if re.MatchString(v) {
			return v
		}
		return "?"
	}
	ctx := r.Context()
	device := strings.ToLower(clean(q.Get("device"), deviceRe))
	// A channel set for this panel in /admin/firmware wins over the one it reports.
	effective := channel
	if device != "" && device != "?" {
		ov, err := s.Store.DeviceChannelOverride(ctx, board, device)
		if err != nil {
			s.Logf("firmware channel override: %v", err)
		} else if ov != "" {
			effective = ov
		}
	}
	fw, ok, err := s.Store.LatestFirmware(ctx, board, effective)
	if err != nil {
		s.Logf("firmware latest: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	dev := store.FirmwareDevice{FeedID: f.ID, Board: board, Device: device,
		Version: clean(q.Get("current"), reportRe), Slot: clean(q.Get("slot"), reportRe), State: clean(q.Get("state"), reportRe),
		Channel: channel}
	if ok {
		dev.Offered = fw.Version
	}
	if err := s.Store.RecordDevice(ctx, dev); err != nil {
		s.Logf("firmware report: %v", err)
	}
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, FirmwareManifest{Schema: 1, Board: board, Channel: fw.Channel, Version: fw.Version,
		URL:  "/api/v1/firmware/" + board + "/" + strconv.FormatInt(fw.ID, 10) + ".bin",
		Size: fw.Size, SHA256: fw.SHA256, CreatedAt: fw.CreatedAt.Format("2006-01-02T15:04:05Z")})
}

func (s *Server) apiFirmwareFile(w http.ResponseWriter, r *http.Request, _ store.Feed) {
	board := r.PathValue("board")
	m := firmFileR.FindStringSubmatch(r.PathValue("file"))
	if m == nil || !boardRe.MatchString(board) {
		s.notFound(w, r)
		return
	}
	id, _ := strconv.ParseInt(m[1], 10, 64)
	fw, err := s.Store.FirmwareData(r.Context(), id)
	if err != nil || fw.Board != board {
		s.notFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.Itoa(len(fw.Data)))
	h.Set("X-Firmware-SHA256", fw.SHA256)
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(fw.Data)
}

// ---- admin ----

type firmwareRow struct {
	ID                            int64
	Board, Channel, Version       string
	Project, Notes, SHA256, Short string
	Size                          string
	When                          string
	CanPromote                    bool
}

type deviceRow struct {
	FeedID, Feed, Board, Device, Version, Slot, State, Channel, Offered, When string
	Label                                                                     string // from the panel's active paired token
	Override                                                                  string // "", "stable" or "test"
	Behind                                                                    bool
}

// firmwareGroup is the uploaded images of one board (panel type).
type firmwareGroup struct {
	Board, Label string
	Images       []firmwareRow
}

type firmwarePage struct {
	Boards  []pick
	Images  []firmwareRow
	Groups  []firmwareGroup // Images grouped by board, known boards first in FirmwareBoards order
	Devices []deviceRow
}

// groupFirmwareImages splits images (already ordered by board, newest first) into one
// group per board: known boards in FirmwareBoards order, then any other board by name.
func groupFirmwareImages(images []firmwareRow) []firmwareGroup {
	byBoard := map[string][]firmwareRow{}
	var boards []string
	for _, im := range images {
		if _, ok := byBoard[im.Board]; !ok {
			boards = append(boards, im.Board)
		}
		byBoard[im.Board] = append(byBoard[im.Board], im)
	}
	rank := func(b string) int {
		for i, kb := range FirmwareBoards {
			if kb.ID == b {
				return i
			}
		}
		return len(FirmwareBoards)
	}
	sort.SliceStable(boards, func(i, j int) bool { return rank(boards[i]) < rank(boards[j]) })
	out := make([]firmwareGroup, 0, len(boards))
	for _, b := range boards {
		out = append(out, firmwareGroup{Board: b, Label: boardLabel(b), Images: byBoard[b]})
	}
	return out
}

func (s *Server) adminFirmwarePage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := s.base(r, "firmware", "Firmware", "Over-the-air updates for the weather panels. Upload the app .bin from a build; panels on the test channel take the newest image of either channel, panels on stable only stable images.")
	fp := &firmwarePage{}
	for _, b := range FirmwareBoards {
		fp.Boards = append(fp.Boards, pick{Value: b.ID, Label: b.Label})
	}
	list, _ := s.Store.ListFirmware(ctx)
	for _, f := range list {
		short := f.SHA256
		if len(short) > 12 {
			short = short[:12]
		}
		fp.Images = append(fp.Images, firmwareRow{ID: f.ID, Board: f.Board, Channel: f.Channel, Version: f.Version,
			Project: f.Project, Notes: f.Notes, SHA256: f.SHA256, Short: short,
			Size: fmt.Sprintf("%.2f MB", float64(f.Size)/1e6), When: f.CreatedAt.In(s.loc).Format("2 Jan 2006 3:04 PM"),
			CanPromote: f.Channel != store.ChannelStable})
	}
	fp.Groups = groupFirmwareImages(fp.Images)
	names := map[string]string{}
	feeds, _ := s.Store.Feeds(ctx)
	for _, f := range feeds {
		names[f.ID] = f.Name
	}
	labels := map[string]string{}
	if toks, err := s.Store.PanelTokens(ctx); err == nil {
		for _, t := range toks { // newest first; keep the newest active label per panel
			if t.Active() && t.Label != "" && labels[t.DeviceID] == "" {
				labels[t.DeviceID] = t.Label
			}
		}
	}
	devs, _ := s.Store.FirmwareDevices(ctx)
	for _, v := range devs {
		name := names[v.FeedID]
		if name == "" {
			name = "(deleted feed)"
		}
		fp.Devices = append(fp.Devices, deviceRow{FeedID: v.FeedID, Feed: name, Board: v.Board, Device: v.Device, Version: v.Version,
			Slot: v.Slot, State: v.State, Channel: v.Channel, Offered: v.Offered, Override: v.ChannelOverride, Label: labels[v.Device],
			When: v.SeenAt.In(s.loc).Format("2 Jan 2006 3:04 PM"), Behind: v.Offered != "" && v.Offered != v.Version})
	}
	d.Firmware = fp
	s.render(w, "firmware.html", "layout", d)
}

func (s *Server) adminFirmwareUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFirmwareBytes+(1<<20))
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		redirectTo(w, r, pathFirmware, "Upload failed: "+err.Error(), "")
		return
	}
	defer r.MultipartForm.RemoveAll()
	board, channel := r.FormValue("board"), r.FormValue("channel")
	chip, ok := boardChip(board)
	if !ok || !store.ValidChannel(channel) {
		redirectTo(w, r, pathFirmware, "Choose a board and a channel.", "")
		return
	}
	file, _, err := r.FormFile("firmware")
	if err != nil {
		redirectTo(w, r, pathFirmware, "Choose a firmware .bin first.", "")
		return
	}
	data, err := readAllLimit(file, maxFirmwareBytes)
	file.Close()
	if err != nil {
		redirectTo(w, r, pathFirmware, "Upload failed: "+err.Error(), "")
		return
	}
	img, err := ParseAppImage(data)
	if err != nil {
		redirectTo(w, r, pathFirmware, "Upload refused: "+err.Error(), "")
		return
	}
	if img.Chip != chip {
		redirectTo(w, r, pathFirmware, fmt.Sprintf("Upload refused: that image is for chip %d, but %s needs chip %d.", img.Chip, board, chip), "")
		return
	}
	notes := strings.TrimSpace(r.FormValue("notes"))
	if len(notes) > 200 {
		notes = notes[:200]
	}
	fw, err := s.Store.AddFirmware(r.Context(), store.Firmware{Board: board, Channel: channel, Version: img.Version,
		Project: img.Project, Chip: img.Chip, Notes: notes, Data: data})
	if err != nil {
		redirectTo(w, r, pathFirmware, "Upload refused: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathFirmware, fmt.Sprintf("Uploaded %s %s for %s (%s).", fw.Project, fw.Version, board, channel), "")
}

func (s *Server) firmwareID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		redirectTo(w, r, pathFirmware, "No such image.", "")
		return 0, false
	}
	return id, true
}

// adminFirmwarePanelChannel sets or clears (Default) the channel galah uses for one panel.
func (s *Server) adminFirmwarePanelChannel(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		redirectTo(w, r, pathFirmware, "Could not read the form.", "")
		return
	}
	board := r.FormValue("board")
	device := strings.ToLower(strings.TrimSpace(r.FormValue("device")))
	channel := r.FormValue("channel")
	if channel == "default" {
		channel = ""
	}
	if device == "" || !deviceRe.MatchString(device) || !boardRe.MatchString(board) {
		redirectTo(w, r, pathFirmware, "Choose a panel with an id.", "")
		return
	}
	if !store.ValidChannelOverride(channel) {
		redirectTo(w, r, pathFirmware, "Choose Default, stable or test.", "")
		return
	}
	if err := s.Store.SetDeviceChannelOverride(r.Context(), board, device, channel); err != nil {
		redirectTo(w, r, pathFirmware, "Could not set the channel: "+err.Error(), "")
		return
	}
	label := channel
	if label == "" {
		label = "Default (the channel it reports)"
	}
	redirectTo(w, r, pathFirmware, fmt.Sprintf("Panel %s is set to %s.", device, label), "")
}

// adminFirmwarePanelRemove removes a report row from a panel without an id.
func (s *Server) adminFirmwarePanelRemove(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if err := s.Store.DeleteDeviceRow(r.Context(), formFeed(r.PostForm), r.PostForm.Get("board")); err != nil {
		redirectTo(w, r, pathFirmware, "Not removed: "+err.Error(), "")
		return
	}
	redirectTo(w, r, pathFirmware, "Removed the old report.", "")
}

func (s *Server) adminFirmwareDelete(w http.ResponseWriter, r *http.Request) {
	if id, ok := s.firmwareID(w, r); ok {
		if err := s.Store.DeleteFirmware(r.Context(), id); err != nil {
			redirectTo(w, r, pathFirmware, "Delete failed: "+err.Error(), "")
			return
		}
		redirectTo(w, r, pathFirmware, "Deleted.", "")
	}
}

func (s *Server) adminFirmwarePromote(w http.ResponseWriter, r *http.Request) {
	if id, ok := s.firmwareID(w, r); ok {
		fw, err := s.Store.PromoteFirmware(r.Context(), id)
		if err != nil {
			redirectTo(w, r, pathFirmware, "Promote failed: "+err.Error(), "")
			return
		}
		redirectTo(w, r, pathFirmware, fmt.Sprintf("%s %s is now on stable.", fw.Board, fw.Version), "")
	}
}
