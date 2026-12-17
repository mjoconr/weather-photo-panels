package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestPanelPairingStore(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "galah.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	s.SetClock(func() time.Time { return now })
	fr, ok := s.FirstFrame(ctx)
	if !ok {
		t.Fatal("no frame")
	}

	p, err := s.StartPairing(ctx, "AABBCCDDEEFF", "jc1060p470")
	if err != nil || p.PollSecret == "" || len(p.UserCode) != 9 || p.UserCode[4] != '-' || p.DeviceID != "aabbccddeeff" {
		t.Fatalf("start: %+v %v", p, err)
	}
	// nothing secret is stored in plaintext
	var hash string
	if err := s.db.QueryRow(`SELECT poll_hash FROM pairing_requests WHERE id = ?`, p.ID).Scan(&hash); err != nil || hash == p.PollSecret || hash != hashSecret(p.PollSecret) {
		t.Fatalf("poll hash: %v", err)
	}
	if res, err := s.PollPairing(ctx, p.ID, "wrong"); err != ErrNotFound {
		t.Fatalf("wrong secret: %+v %v", res, err)
	}
	if res, _ := s.PollPairing(ctx, p.ID, p.PollSecret); res.Status != PairPending || res.Token != "" {
		t.Fatalf("pending: %+v", res)
	}
	if pend, _ := s.PendingPairs(ctx); len(pend) != 1 || pend[0].UserCode != p.UserCode {
		t.Fatalf("pending list: %+v", pend)
	}
	if err := s.ApprovePairing(ctx, p.ID, "nosuchframe", ""); err == nil {
		t.Fatal("unknown frame approved")
	}
	if err := s.ApprovePairing(ctx, p.ID, fr.ID, " Kitchen "); err != nil {
		t.Fatal(err)
	}
	if err := s.RejectPairing(ctx, p.ID); err != ErrPairNotPending {
		t.Fatalf("reject after approve: %v", err)
	}
	res, err := s.PollPairing(ctx, p.ID, p.PollSecret)
	if err != nil || res.Status != PairApproved || len(res.Token) != 64 || res.FrameID != fr.ID {
		t.Fatalf("approved poll: %+v %v", res, err)
	}
	// single use: the request is gone
	if _, err := s.PollPairing(ctx, p.ID, p.PollSecret); err != ErrNotFound {
		t.Fatalf("second poll: %v", err)
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM panel_tokens WHERE token_hash = ?`, res.Token).Scan(&n)
	if n != 0 {
		t.Fatal("plaintext token stored")
	}
	toks, _ := s.PanelTokens(ctx)
	if len(toks) != 1 || toks[0].Label != "Kitchen" || toks[0].DeviceID != "aabbccddeeff" || !toks[0].Active() || !toks[0].LastSeenAt.IsZero() {
		t.Fatalf("tokens: %+v", toks)
	}
	// panel token and the shared token both resolve to the frame
	if f, ok := s.FrameForToken(ctx, res.Token); !ok || f.ID != fr.ID {
		t.Fatal("panel token not accepted")
	}
	if f, ok := s.FrameForToken(ctx, fr.Token); !ok || f.ID != fr.ID {
		t.Fatal("shared token not accepted")
	}
	if _, ok := s.FrameForToken(ctx, "nope"); ok {
		t.Fatal("bad token accepted")
	}
	toks, _ = s.PanelTokens(ctx)
	if toks[0].LastSeenAt.Unix() != now.Unix() {
		t.Fatalf("last seen: %v", toks[0].LastSeenAt)
	}
	// revoke stops it at once; a revoked token can then be removed
	if err := s.DeletePanelToken(ctx, toks[0].ID); err == nil {
		t.Fatal("active token deleted")
	}
	if err := s.RevokePanelToken(ctx, toks[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.FrameForToken(ctx, res.Token); ok {
		t.Fatal("revoked token accepted")
	}
	if err := s.RevokePanelToken(ctx, toks[0].ID); err == nil {
		t.Fatal("double revoke")
	}
	if err := s.DeletePanelToken(ctx, toks[0].ID); err != nil {
		t.Fatal(err)
	}

	// reject: answered once
	p2, _ := s.StartPairing(ctx, "112233445566", "jc8012p4a1")
	if err := s.RejectPairing(ctx, p2.ID); err != nil {
		t.Fatal(err)
	}
	if res, _ := s.PollPairing(ctx, p2.ID, p2.PollSecret); res.Status != PairRejected || res.Token != "" {
		t.Fatalf("rejected: %+v", res)
	}
	if _, err := s.PollPairing(ctx, p2.ID, p2.PollSecret); err != ErrNotFound {
		t.Fatal("rejected answered twice")
	}

	// expiry: pending requests cannot be approved after 10 minutes
	p3, _ := s.StartPairing(ctx, "223344556677", "jc1060p470")
	now = now.Add(PairTTL + time.Second)
	if err := s.ApprovePairing(ctx, p3.ID, fr.ID, ""); err != ErrPairNotPending {
		t.Fatalf("approve expired: %v", err)
	}
	if pend, _ := s.PendingPairs(ctx); len(pend) != 0 {
		t.Fatalf("expired still listed: %+v", pend)
	}
	if res, _ := s.PollPairing(ctx, p3.ID, p3.PollSecret); res.Status != PairExpired {
		t.Fatalf("expired: %+v", res)
	}
	// an approval not picked up in time expires too
	p4, _ := s.StartPairing(ctx, "334455667788", "jc1060p470")
	_ = s.ApprovePairing(ctx, p4.ID, fr.ID, "")
	now = now.Add(PairTTL + time.Second)
	if res, _ := s.PollPairing(ctx, p4.ID, p4.PollSecret); res.Status != PairExpired || res.Token != "" {
		t.Fatalf("approved but expired: %+v", res)
	}

	// cap on open requests
	for i := 0; i < MaxPendingPairs; i++ {
		if _, err := s.StartPairing(ctx, "aabbccddee"+string(rune('a'+i%6))+string(rune('a'+i/6)), "jc1060p470"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.StartPairing(ctx, "ffffffffffff", "jc1060p470"); err != ErrTooManyPairs {
		t.Fatalf("cap: %v", err)
	}
	if _, err := s.StartPairing(ctx, "", "jc1060p470"); err == nil {
		t.Fatal("blank device accepted")
	}

	// deleting a frame removes its panel tokens
	f2, _ := s.CreateFrame(ctx, "Second")
	now = now.Add(PairTTL * 3) // let the capped requests expire
	p5, _ := s.StartPairing(ctx, "445566778899", "jc1060p470")
	_ = s.ApprovePairing(ctx, p5.ID, f2.ID, "")
	res5, _ := s.PollPairing(ctx, p5.ID, p5.PollSecret)
	if err := s.DeleteFrame(ctx, f2.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.FrameForToken(ctx, res5.Token); ok {
		t.Fatal("token of deleted frame accepted")
	}
}

func TestNormalizeUserCode(t *testing.T) {
	for in, want := range map[string]string{"abcd-efgh": "ABCD-EFGH", " abcdefgh ": "ABCD-EFGH", "ab cd ef gh": "ABCD-EFGH", "x": "X"} {
		if got := NormalizeUserCode(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

// Opening an existing database (before and after the pairing tables) keeps its data and
// is idempotent.
func TestPanelPairingMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	fr, _ := s.FirstFrame(ctx)
	s.Close()
	db, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE panel_tokens; DROP TABLE pairing_requests`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	var tok string
	for i := 0; i < 2; i++ {
		s, err = Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		f, ok := s.FirstFrame(ctx)
		if !ok || f.ID != fr.ID || f.Token != fr.Token {
			t.Fatalf("open %d lost the frame", i)
		}
		if i == 0 {
			p, err := s.StartPairing(ctx, "aabbccddeeff", "jc1060p470")
			if err != nil {
				t.Fatal(err)
			}
			_ = s.ApprovePairing(ctx, p.ID, f.ID, "")
			res, _ := s.PollPairing(ctx, p.ID, p.PollSecret)
			tok = res.Token
		}
		if _, ok := s.FrameForToken(ctx, tok); !ok {
			t.Fatalf("open %d: panel token lost", i)
		}
		s.Close()
	}
}
