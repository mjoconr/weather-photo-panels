package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

const (
	gFam   = "111-1@g.us"
	gKids  = "222-2@g.us"
	gOther = "333-3@g.us"
)

func ins(t *testing.T, s *Store, id, chat, sender, senderJID string) {
	t.Helper()
	p := Photo{ID: id, OrigSHA256: "o" + id, SHA256: "r" + id, Source: "whatsapp", GroupJID: chat, GroupName: "name-" + chat,
		Sender: sender, SenderJID: senderJID, MsgID: "m" + id, AccountJID: "61400000000@s.whatsapp.net",
		TakenAt: time.Unix(1700000000, 0), CreatedAt: time.Unix(1700000000, 0)}
	if chat == "" {
		p.Source, p.MsgID = "upload", ""
	}
	if err := s.InsertPhoto(context.Background(), p); err != nil {
		t.Fatal(err)
	}
}

func idSet(ps []Photo) map[string]bool {
	m := map[string]bool{}
	for _, p := range ps {
		m[p.ID] = true
	}
	return m
}

func frameIDs(t *testing.T, s *Store, f Frame) map[string]bool {
	t.Helper()
	ps, err := s.ListFramePhotos(context.Background(), f, 0)
	if err != nil {
		t.Fatal(err)
	}
	return idSet(ps)
}

func TestFrameSelectionRules(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	ins(t, s, "a", gFam, "Ann", "ann@lid")
	ins(t, s, "b", gFam, "Bob", "bob@lid")
	ins(t, s, "c", gKids, "Ann", "ann@lid")
	ins(t, s, "d", gOther, "Cy", "cy@lid")
	ins(t, s, "u", "", "", "")
	ins(t, s, "f", gFam, "Eve", "") // no JID: identified by name

	f, err := s.CreateFrame(ctx, "Sister")
	if err != nil {
		t.Fatal(err)
	}
	if got := frameIDs(t, s, f); len(got) != 0 {
		t.Fatalf("new frame shows nothing, got %v", got)
	}
	// ticked chat, everyone
	if err := s.SetFrameRules(ctx, f.ID, false, false, []string{gFam}, nil); err != nil {
		t.Fatal(err)
	}
	f, _, _ = s.Frame(ctx, f.ID)
	if got := frameIDs(t, s, f); len(got) != 3 || !got["a"] || !got["b"] || !got["f"] {
		t.Fatalf("chat rule: %v", got)
	}
	// plus sender filter within the chat
	_ = s.SetFrameRules(ctx, f.ID, false, false, []string{gFam, gKids}, []string{"ann@lid"})
	f, _, _ = s.Frame(ctx, f.ID)
	if got := frameIDs(t, s, f); len(got) != 2 || !got["a"] || !got["c"] {
		t.Fatalf("sender rule: %v", got)
	}
	// name-key sender (no jid) works as well
	_ = s.SetFrameRules(ctx, f.ID, false, false, []string{gFam}, []string{"ann@lid", "name:eve"})
	f, _, _ = s.Frame(ctx, f.ID)
	if got := frameIDs(t, s, f); len(got) != 2 || !got["a"] || !got["f"] {
		t.Fatalf("mixed keys: %v", got)
	}
	// all groups (incl. later ones), uploads excluded unless asked
	_ = s.SetFrameRules(ctx, f.ID, true, false, nil, nil)
	f, _, _ = s.Frame(ctx, f.ID)
	if got := frameIDs(t, s, f); len(got) != 5 || got["u"] {
		t.Fatalf("all groups: %v", got)
	}
	ins(t, s, "e", "444-4@g.us", "Dee", "dee@lid") // a group added later
	if got := frameIDs(t, s, f); !got["e"] {
		t.Fatalf("later group not included: %v", got)
	}
	_ = s.SetFrameRules(ctx, f.ID, true, true, nil, nil)
	f, _, _ = s.Frame(ctx, f.ID)
	if got := frameIDs(t, s, f); !got["u"] || len(got) != 7 {
		t.Fatalf("uploads: %v", got)
	}
	// overrides: never beats rule, always beats missing rule
	_ = s.SetOverride(ctx, f.ID, "a", OverrideNever)
	_ = s.SetRulesOnly(ctx, f.ID, false, false, []string{gKids})
	f, _, _ = s.Frame(ctx, f.ID)
	_ = s.SetOverride(ctx, f.ID, "d", OverrideAlways)
	_ = s.SetOverride(ctx, f.ID, "c", OverrideNever)
	if got := frameIDs(t, s, f); len(got) != 1 || !got["d"] {
		t.Fatalf("overrides: %v", got)
	}
	// global hide removes it everywhere
	_ = s.SetHidden(ctx, "d", true)
	if got := frameIDs(t, s, f); len(got) != 0 {
		t.Fatalf("hidden still on frame: %v", got)
	}
	if s.PhotoInFrame(ctx, f, "d") || s.CountFramePhotos(ctx, f) != 0 {
		t.Fatal("PhotoInFrame/Count disagree")
	}
}

// SetRulesOnly is a test helper changing just the chat list.
func (s *Store) SetRulesOnly(ctx context.Context, id string, all, up bool, chats []string) error {
	f, _, _ := s.Frame(ctx, id)
	return s.SetFrameRules(ctx, id, all, up, chats, f.Senders)
}

func TestSetFrameShownUsesSmallestOverride(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	ins(t, s, "a", gFam, "Ann", "ann@lid")
	f, _ := s.CreateFrame(ctx, "F")
	_ = s.SetFrameRules(ctx, f.ID, false, false, []string{gFam}, nil)
	if err := s.SetFrameShown(ctx, f.ID, "a", true); err != nil { // rule already shows it
		t.Fatal(err)
	}
	if ov, _ := s.Overrides(ctx, "a"); len(ov) != 0 {
		t.Fatalf("redundant override: %v", ov)
	}
	_ = s.SetFrameShown(ctx, f.ID, "a", false)
	if ov, _ := s.Overrides(ctx, "a"); ov[f.ID] != OverrideNever {
		t.Fatalf("want never: %v", ov)
	}
	_ = s.SetFrameShown(ctx, f.ID, "a", true) // back to following the rule
	if ov, _ := s.Overrides(ctx, "a"); len(ov) != 0 {
		t.Fatalf("override not cleared: %v", ov)
	}
	// rule change later: photo from a non-ticked chat shown by "always"
	ins(t, s, "x", gOther, "Cy", "cy@lid")
	_ = s.SetFrameShown(ctx, f.ID, "x", true)
	if ov, _ := s.Overrides(ctx, "x"); ov[f.ID] != OverrideAlways {
		t.Fatalf("want always: %v", ov)
	}
}

func TestMultiSourcePhotoMatchesAnySource(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	ins(t, s, "a", gFam, "Ann", "ann@lid")
	added, err := s.AddSource(ctx, "a", Source{ChatJID: gKids, ChatType: ChatGroup, SenderJID: "bob@lid", SenderName: "Bob", MsgID: "other-msg"})
	if err != nil || !added {
		t.Fatalf("add source: %v %v", added, err)
	}
	if again, _ := s.AddSource(ctx, "a", Source{ChatJID: gKids, ChatType: ChatGroup, MsgID: "other-msg"}); again {
		t.Fatal("same chat+message added twice")
	}
	kids, _ := s.CreateFrame(ctx, "Kids")
	_ = s.SetFrameRules(ctx, kids.ID, false, false, []string{gKids}, []string{"bob@lid"})
	kids, _, _ = s.Frame(ctx, kids.ID)
	if got := frameIDs(t, s, kids); !got["a"] {
		t.Fatalf("second source should qualify: %v", got)
	}
	// sender must belong to the SAME source as the chat
	_ = s.SetFrameRules(ctx, kids.ID, false, false, []string{gKids}, []string{"ann@lid"})
	kids, _, _ = s.Frame(ctx, kids.ID)
	if got := frameIDs(t, s, kids); got["a"] {
		t.Fatalf("chat from one source and sender from another must not combine: %v", got)
	}
	if srcs, _ := s.Sources(ctx, "a"); len(srcs) != 2 {
		t.Fatalf("sources: %d", len(srcs))
	}
	// a message already merged as a source counts as ingested, via any account
	if !s.HasMessage(ctx, gKids, "other-msg") || s.HasMessage(ctx, gKids, "nope") {
		t.Fatal("HasMessage should see merged sources")
	}
}

func TestFrameTokensAndLegacyToken(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	legacy, _ := s.Setting(ctx, SettingDeviceToken, "")
	first, ok := s.FirstFrame(ctx)
	if !ok || first.Token != legacy || legacy == "" || !first.AllGroups || !first.IncludeUploads {
		t.Fatalf("first frame should carry the device token and show everything: %+v legacy=%q", first, legacy)
	}
	f2, _ := s.CreateFrame(ctx, "Second")
	if got, ok := s.FrameByToken(ctx, f2.Token); !ok || got.ID != f2.ID {
		t.Fatal("token -> frame")
	}
	if got, ok := s.FrameByToken(ctx, legacy); !ok || got.ID != first.ID {
		t.Fatal("legacy token -> first frame")
	}
	if _, ok := s.FrameByToken(ctx, ""); ok {
		t.Fatal("empty token")
	}
	if _, ok := s.FrameByToken(ctx, "nope"); ok {
		t.Fatal("bad token")
	}
	// regenerating the first frame's token mirrors into settings (rollback safety)
	nt, err := s.RegenerateFrameToken(ctx, first.ID)
	if err != nil || nt == legacy {
		t.Fatal(err)
	}
	if got, _ := s.Setting(ctx, SettingDeviceToken, ""); got != nt {
		t.Fatal("settings not mirrored")
	}
	if _, ok := s.FrameByToken(ctx, legacy); ok {
		t.Fatal("old token still works")
	}
	// legacy API still answers
	if tok, _ := s.DeviceToken(ctx); tok != nt {
		t.Fatal("DeviceToken")
	}
	// deleting: cannot delete the last; deleting the first promotes the next
	if err := s.DeleteFrame(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Setting(ctx, SettingDeviceToken, ""); got != f2.Token {
		t.Fatal("settings should now mirror the next frame")
	}
	if err := s.DeleteFrame(ctx, f2.ID); err != ErrLastFrame {
		t.Fatalf("want ErrLastFrame, got %v", err)
	}
}

func TestMigrationFromPreFramesDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.EnsureDefaults(ctx)
	tok, _ := s.Setting(ctx, SettingDeviceToken, "")
	ins(t, s, "a", gFam, "Ann", "ann@lid")
	ins(t, s, "u", "", "", "")
	// turn it back into a version-1 database
	for _, q := range []string{
		"DROP TABLE frame_overrides", "DROP TABLE frame_senders", "DROP TABLE frame_chats", "DROP TABLE frames", "DROP TABLE photo_sources",
		"ALTER TABLE photos DROP COLUMN phash", "ALTER TABLE photos DROP COLUMN phash_color", "ALTER TABLE photos DROP COLUMN dup_of",
		"ALTER TABLE photos DROP COLUMN dup_dist", "ALTER TABLE photos DROP COLUMN dup_state",
	} {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.Close()
	for i := 0; i < 2; i++ { // twice: migration is idempotent
		s, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.EnsureDefaults(ctx); err != nil {
			t.Fatal(err)
		}
		frames, _ := s.Frames(ctx)
		if len(frames) != 1 || frames[0].Token != tok || !frames[0].AllGroups || !frames[0].IncludeUploads {
			t.Fatalf("migrated frame: %+v", frames)
		}
		if got := frameIDs(t, s, frames[0]); len(got) != 2 {
			t.Fatalf("old token should still see both photos: %v", got)
		}
		srcs, _ := s.Sources(ctx, "a")
		if len(srcs) != 1 || srcs[0].ChatJID != gFam || srcs[0].ChatType != ChatGroup || srcs[0].SenderName != "Ann" || srcs[0].MsgID != "ma" {
			t.Fatalf("backfilled source: %+v", srcs)
		}
		if us, _ := s.Sources(ctx, "u"); len(us) != 1 || us[0].ChatType != ChatUpload {
			t.Fatalf("upload source: %+v", us)
		}
		s.Close()
	}
}

func TestSendersSeenAndChats(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	ins(t, s, "a", gFam, "Ann", "ann@lid")
	ins(t, s, "b", gFam, "Ann", "ann@lid")
	ins(t, s, "c", gKids, "Bob", "bob@lid")
	_ = s.UpsertGroup(ctx, WatchedGroup{JID: gFam, Name: "Family", Enabled: true})
	senders, _ := s.SendersSeen(ctx, true)
	if len(senders) != 1 || senders[0].Key != "ann@lid" || senders[0].Photos != 2 {
		t.Fatalf("ticked senders: %+v", senders)
	}
	if all, _ := s.SendersSeen(ctx, false); len(all) != 2 {
		t.Fatalf("all senders: %+v", all)
	}
	chats, _ := s.ChatsSeen(ctx)
	if len(chats) != 2 || chats[0].JID != gFam || chats[0].Photos != 2 || chats[0].Type != ChatGroup {
		t.Fatalf("chats: %+v", chats)
	}
}

func TestDuplicateMessageAcrossAccounts(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	ins(t, s, "a", gFam, "Ann", "ann@lid")
	// same chat+message id seen again through a different linked account
	other := Photo{ID: "z", OrigSHA256: "oz", SHA256: "rz", Source: "whatsapp", GroupJID: gFam, MsgID: "ma", AccountJID: "61499999999@s.whatsapp.net"}
	if err := s.InsertPhoto(ctx, other); err != ErrDuplicate {
		t.Fatalf("want ErrDuplicate, got %v", err)
	}
	if id, ok := s.PhotoByMessage(ctx, gFam, "ma"); !ok || id != "a" {
		t.Fatal("lookup by message")
	}
}

func TestSignatureNearestAndMerge(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	ins(t, s, "a", gFam, "Ann", "ann@lid")
	ins(t, s, "b", gKids, "Bob", "bob@lid")
	_ = s.SetSignature(ctx, "a", Signature{Hash: 0xFFFF0000FFFF0000, Color: 0x808080})
	if id, d, ok := s.NearestSignature(ctx, Signature{Hash: 0xFFFF0000FFFF0003, Color: 0x828282}); !ok || id != "a" || d != 2 {
		t.Fatalf("nearest: %v %v %v", id, d, ok)
	}
	if _, _, ok := s.NearestSignature(ctx, Signature{Hash: 0xFFFF0000FFFF0003, Color: 0x202020}); ok {
		t.Fatal("colour gate should reject a very different mean colour")
	}
	if left, _ := s.PhotosWithoutSignature(ctx, 10); len(left) != 1 || left[0].ID != "b" {
		t.Fatalf("without signature: %v", left)
	}
	if err := s.FlagPossibleDup(ctx, "b", "a", 7); err != nil {
		t.Fatal(err)
	}
	pairs, _ := s.PossibleDuplicates(ctx)
	if len(pairs) != 1 || pairs[0].Photo.ID != "b" || pairs[0].Other.ID != "a" || pairs[0].Dist != 7 || s.CountPossibleDuplicates(ctx) != 1 {
		t.Fatalf("pairs: %+v", pairs)
	}
	// merge b into a: b hidden, a gains b's source, so a frame ticking only kids shows a
	if err := s.MergePhotos(ctx, "a", "b"); err != nil {
		t.Fatal(err)
	}
	if err := s.MergePhotos(ctx, "a", "b"); err != nil { // idempotent
		t.Fatal(err)
	}
	if srcs, _ := s.Sources(ctx, "a"); len(srcs) != 2 {
		t.Fatalf("merged sources: %d", len(srcs))
	}
	if b, _ := s.Photo(ctx, "b"); !b.Hidden || b.DupState != "merged" {
		t.Fatalf("b: %+v", b)
	}
	if s.CountPossibleDuplicates(ctx) != 0 {
		t.Fatal("still flagged")
	}
	kids, _ := s.CreateFrame(ctx, "Kids")
	_ = s.SetFrameRules(ctx, kids.ID, false, false, []string{gKids}, nil)
	kids, _, _ = s.Frame(ctx, kids.ID)
	if got := frameIDs(t, s, kids); !got["a"] || got["b"] {
		t.Fatalf("kids frame: %v", got)
	}
	// restoring the hidden one brings it back with its own sources
	_ = s.SetHidden(ctx, "b", false)
	if got := frameIDs(t, s, kids); !got["a"] || !got["b"] {
		t.Fatalf("after restore: %v", got)
	}
	if b, _ := s.Photo(ctx, "b"); b.DupState != "kept" {
		t.Fatalf("restored state: %q", b.DupState)
	}
}

func TestKeepBothResolves(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	ins(t, s, "a", gFam, "Ann", "ann@lid")
	ins(t, s, "b", gFam, "Ann", "ann@lid")
	_ = s.FlagPossibleDup(ctx, "b", "a", 8)
	if err := s.KeepBoth(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if s.CountPossibleDuplicates(ctx) != 0 {
		t.Fatal("not resolved")
	}
	if err := s.FlagPossibleDup(ctx, "b", "a", 8); err == nil {
		t.Fatal("a resolved pair must not be flagged again")
	}
}
