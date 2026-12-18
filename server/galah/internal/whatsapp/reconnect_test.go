package whatsapp

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"

	"github.com/mjoconr/galah/internal/store"
)

// fakeClock records scheduled timers so tests can fire them by hand.
type fakeClock struct {
	mu     sync.Mutex
	timers []*fakeTimer
}

type fakeTimer struct {
	d       time.Duration
	f       func()
	stopped bool
	fired   bool
}

func (t *fakeTimer) Stop() bool {
	t.stopped = true
	return true
}

func (c *fakeClock) after(d time.Duration, f func()) rcTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{d: d, f: f}
	c.timers = append(c.timers, t)
	return t
}

// pending returns the timers not yet stopped or fired.
func (c *fakeClock) pending() []*fakeTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*fakeTimer
	for _, t := range c.timers {
		if !t.stopped && !t.fired {
			out = append(out, t)
		}
	}
	return out
}

// fireDue fires the single pending timer and waits for the reconnect goroutine it starts.
func (c *fakeClock) fireDue(t *testing.T) time.Duration {
	t.Helper()
	p := c.pending()
	if len(p) != 1 {
		t.Fatalf("want exactly 1 pending timer, have %d", len(p))
	}
	p[0].fired = true
	p[0].f()
	return p[0].d
}

type rcFixture struct {
	s     *Service
	st    *store.Store
	clock *fakeClock
	acc   string
	c     *whatsmeow.Client

	mu       sync.Mutex
	connects int
	connErr  error
}

func (f *rcFixture) setConnErr(err error) {
	f.mu.Lock()
	f.connErr = err
	f.mu.Unlock()
}

func (f *rcFixture) nConnects() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connects
}

func (f *rcFixture) attempts() int {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	return f.s.accts[f.acc].rcAttempt
}

func (f *rcFixture) lastErr() string {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	return f.s.accts[f.acc].lastErr
}

// waitConnects waits until the fake connect has been called n times.
func (f *rcFixture) waitConnects(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if f.nConnects() >= n {
			// let reconnectNow finish its bookkeeping after connect returns
			time.Sleep(20 * time.Millisecond)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("connect called %d times, want %d", f.nConnects(), n)
}

func newRCFixture(t *testing.T) *rcFixture {
	t.Helper()
	s, st, ctx := multiService(t)
	id := addDevice(t, s, ctx, "61400000001", 3)
	acc := id.ToNonAD().String()
	if _, err := st.SaveAccountDevice(ctx, acc, id.String(), id.User, "", "A"); err != nil {
		t.Fatal(err)
	}
	f := &rcFixture{s: s, st: st, clock: &fakeClock{}, acc: acc}
	f.c = whatsmeow.NewClient(deviceOf(t, s, ctx, id), waLog.Noop)
	s.rc = &reconnectHooks{
		after: f.clock.after,
		rand:  func() float64 { return 0.5 }, // no jitter
		connect: func(*whatsmeow.Client) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.connects++
			return f.connErr
		},
	}
	s.accts = map[string]*acct{acc: {jid: acc, client: f.c, connected: true}}
	return f
}

func within(d, base time.Duration) bool {
	return float64(d) >= float64(base)*0.8-1 && float64(d) <= float64(base)*1.2+1
}

func TestBackoffScheduleJitterAndCap(t *testing.T) {
	want := []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute}
	for n, w := range want {
		if got := reconnectBase(n); got != w {
			t.Errorf("attempt %d: base %s, want %s", n, got, w)
		}
		if got := reconnectDelay(n, 0.5); got != w {
			t.Errorf("attempt %d: mid jitter %s, want %s", n, got, w)
		}
		if lo, hi := reconnectDelay(n, 0), reconnectDelay(n, 0.999999); lo != w*8/10 || hi < w*12/10-time.Millisecond || hi > w*12/10 {
			t.Errorf("attempt %d: jitter range %s..%s, want %s..%s", n, lo, hi, w*8/10, w*12/10)
		}
	}
	for _, n := range []int{6, 7, 50, 1000} {
		if got := reconnectBase(n); got != 15*time.Minute {
			t.Errorf("attempt %d: %s, want cap 15m", n, got)
		}
	}
	if reconnectBase(-3) != 5*time.Second {
		t.Error("negative attempt should use the first step")
	}
	for i := 0; i < 2000; i++ {
		for n := 0; n < 8; n++ {
			if d := reconnectDelay(n, float64(i)/2000); !within(d, reconnectBase(n)) {
				t.Fatalf("attempt %d: delay %s outside +/-20%% of %s", n, d, reconnectBase(n))
			}
		}
	}
}

// Repeated drops without a healthy period keep escalating 5s, 15s, 45s ... up to the cap.
func TestRapidFlapEscalatesBackoff(t *testing.T) {
	f := newRCFixture(t)
	want := []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	for i, w := range want {
		f.s.handleEvent(f.c, &events.Connected{})
		f.s.handleEvent(f.c, &events.Disconnected{}) // drops again well before 2 minutes
		p := f.clock.pending()
		if len(p) != 1 || p[0].d != w {
			t.Fatalf("flap %d: pending %v, want one timer of %s", i, p, w)
		}
		f.clock.fireDue(t)
		f.waitConnects(t, i+1)
	}
	if f.attempts() != len(want) {
		t.Errorf("attempts %d, want %d", f.attempts(), len(want))
	}
}

// Failed reconnect attempts escalate too, and the status says when the next try is.
func TestFailedAttemptsEscalate(t *testing.T) {
	f := newRCFixture(t)
	f.setConnErr(errors.New("dial tcp: no route to host"))
	f.s.handleEvent(f.c, &events.Disconnected{})
	if got := f.lastErr(); got != "connection lost; reconnecting in 5s" {
		t.Errorf("status %q", got)
	}
	for i, w := range []time.Duration{15 * time.Second, 45 * time.Second, 2 * time.Minute} {
		f.clock.fireDue(t)
		f.waitConnects(t, i+1)
		p := f.clock.pending()
		if len(p) != 1 || p[0].d != w {
			t.Fatalf("after failure %d: pending timers want one of %s", i, w)
		}
	}
}

// After the link stays up for the healthy period the backoff starts again at 5 s.
func TestHealthyUptimeResetsBackoff(t *testing.T) {
	f := newRCFixture(t)
	for i := 0; i < 3; i++ { // escalate to the 4th attempt
		f.s.handleEvent(f.c, &events.Connected{})
		f.s.handleEvent(f.c, &events.Disconnected{})
		f.clock.fireDue(t)
		f.waitConnects(t, i+1)
	}
	f.s.handleEvent(f.c, &events.Connected{})
	p := f.clock.pending()
	if len(p) != 1 || p[0].d != reconnectHealthy {
		t.Fatalf("after login: want the healthy-uptime timer, got %d timers", len(p))
	}
	f.clock.fireDue(t) // 2 minutes connected
	if f.attempts() != 0 {
		t.Fatalf("attempts after healthy uptime: %d, want 0", f.attempts())
	}
	f.s.handleEvent(f.c, &events.Disconnected{})
	if p := f.clock.pending(); len(p) != 1 || p[0].d != 5*time.Second {
		t.Errorf("after healthy uptime the next delay should be 5s")
	}
}

// A healthy timer that was cancelled by an early drop must not reset the backoff later.
func TestStaleHealthyTimerIgnored(t *testing.T) {
	f := newRCFixture(t)
	f.s.handleEvent(f.c, &events.Disconnected{})
	f.clock.fireDue(t)
	f.waitConnects(t, 1)
	f.s.handleEvent(f.c, &events.Connected{})
	up := f.clock.pending()[0]
	f.s.handleEvent(f.c, &events.Disconnected{})
	up.f() // fires late, after the drop
	if f.attempts() != 2 {
		t.Errorf("attempts %d, want 2 (stale healthy timer must not reset)", f.attempts())
	}
}

func TestTerminalEventsHaltReconnects(t *testing.T) {
	cases := []struct {
		name string
		evt  any
		want string
	}{
		{"client outdated", &events.ClientOutdated{}, "client outdated; update galah"},
		{"stream replaced", &events.StreamReplaced{}, "replaced by another connection of the same device; not reconnecting"},
		{"temporary ban", &events.TemporaryBan{Expire: time.Hour}, "temporarily banned by WhatsApp for 1h0m0s; not reconnecting"},
		{"connect failure", &events.ConnectFailure{Reason: events.ConnectFailureBadUserAgent}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newRCFixture(t)
			f.s.handleEvent(f.c, &events.Disconnected{}) // a reconnect is pending
			if len(f.clock.pending()) != 1 {
				t.Fatal("setup: expected a pending reconnect")
			}
			f.s.handleEvent(f.c, c.evt)
			if p := f.clock.pending(); len(p) != 0 {
				t.Errorf("pending reconnect not cancelled: %d timers", len(p))
			}
			f.s.handleEvent(f.c, &events.Disconnected{}) // must not restart reconnecting
			if p := f.clock.pending(); len(p) != 0 {
				t.Errorf("reconnect scheduled after terminal event")
			}
			if f.nConnects() != 0 {
				t.Errorf("connect called %d times", f.nConnects())
			}
			a, _, _ := f.st.AccountByJID(context.Background(), f.acc)
			if a.Status != store.AccountDisconnected {
				t.Errorf("stored status %q", a.Status)
			}
			if c.want != "" && a.LastDisconnectReason != c.want {
				t.Errorf("stored reason %q, want %q", a.LastDisconnectReason, c.want)
			}
			if f.lastErr() == "" {
				t.Error("account should show why it stopped")
			}
		})
	}
}

// LoggedOut drops the client; nothing reconnects afterwards.
func TestLoggedOutHaltsReconnects(t *testing.T) {
	f := newRCFixture(t)
	f.s.handleEvent(f.c, &events.Disconnected{})
	id := *f.c.Store.ID
	f.s.onLoggedOut(f.c, id, &events.LoggedOut{Reason: events.ConnectFailureLoggedOut})
	if p := f.clock.pending(); len(p) != 0 {
		t.Errorf("pending reconnect not cancelled on logout")
	}
	f.s.handleEvent(f.c, &events.Disconnected{})
	if p := f.clock.pending(); len(p) != 0 {
		t.Errorf("reconnect scheduled after logout")
	}
	a, _, _ := f.st.AccountByJID(context.Background(), f.acc)
	if a.Status != store.AccountLoggedOut {
		t.Errorf("status %q, want logged_out", a.Status)
	}
}

// A reconnect attempt that finds the device deleted stops trying.
func TestDeletedDeviceHaltsReconnects(t *testing.T) {
	f := newRCFixture(t)
	f.setConnErr(wastore.ErrDeviceDeleted)
	f.s.handleEvent(f.c, &events.Disconnected{})
	f.clock.fireDue(t)
	f.waitConnects(t, 1)
	if p := f.clock.pending(); len(p) != 0 {
		t.Errorf("reconnect scheduled for a deleted device")
	}
}

func TestCancelOnDisableUnlinkAndClose(t *testing.T) {
	for _, how := range []string{"disable", "unlink", "close"} {
		t.Run(how, func(t *testing.T) {
			f := newRCFixture(t)
			ctx := context.Background()
			f.s.handleEvent(f.c, &events.Disconnected{})
			p := f.clock.pending()
			if len(p) != 1 {
				t.Fatal("setup: expected a pending reconnect")
			}
			timer := p[0]
			var err error
			switch how {
			case "disable":
				err = f.s.SetAccountEnabled(ctx, f.acc, false)
			case "unlink":
				err = f.s.Unlink(ctx, f.acc)
			case "close":
				err = f.s.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			if !timer.stopped {
				t.Errorf("pending reconnect timer not stopped on %s", how)
			}
			timer.f() // even if it had already fired, it must do nothing
			time.Sleep(30 * time.Millisecond)
			f.s.handleEvent(f.c, &events.Disconnected{})
			if n := f.nConnects(); n != 0 {
				t.Errorf("connect called %d times after %s", n, how)
			}
			if p := f.clock.pending(); len(p) != 0 {
				t.Errorf("timer pending after %s", how)
			}
		})
	}
}

// Enabling an account whose reconnect is waiting skips the remaining wait.
func TestEnableRetriesNow(t *testing.T) {
	f := newRCFixture(t)
	f.s.handleEvent(f.c, &events.Disconnected{})
	dev := f.c.Store
	if err := f.s.startAccount(f.acc, dev); err != nil {
		t.Fatal(err)
	}
	f.waitConnects(t, 1)
	if p := f.clock.pending(); len(p) != 0 {
		t.Errorf("old timer still pending")
	}
}

func TestBuildClientDisablesWhatsmeowAutoReconnect(t *testing.T) {
	s, _, _ := multiService(t)
	c := s.buildClient(s.container.NewDevice())
	if c.EnableAutoReconnect {
		t.Error("whatsmeow auto-reconnect must be disabled")
	}
}

func TestKeepAliveTimeoutDropsDeadSocketOnlyWhenLong(t *testing.T) {
	f := newRCFixture(t)
	f.s.handleEvent(f.c, &events.KeepAliveTimeout{ErrorCount: 1, LastSuccess: time.Now().Add(-time.Minute)})
	f.s.handleEvent(f.c, &events.KeepAliveTimeout{ErrorCount: 9, LastSuccess: time.Now().Add(-4 * time.Minute)})
	if p := f.clock.pending(); len(p) != 0 {
		t.Error("keepalive handling must not schedule timers itself (Disconnected does)")
	}
}
