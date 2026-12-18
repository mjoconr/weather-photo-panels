package whatsapp

// Reconnect manager
//
// whatsmeow's built-in auto-reconnect retries on a short linear ramp (2 s, 4 s, 6 s ...
// capped at 30 s) for ever, and it resets nothing on a flapping link. buildClient turns it
// off (EnableAutoReconnect = false) and every linked account gets this manager instead:
//
//   - after the server or the network drops the socket (events.Disconnected), or a
//     connection attempt fails, the account reconnects after an exponential, jittered
//     delay: about 5 s, 15 s, 45 s, 2 min, 5 min, then 15 min at most, each +/-20%;
//   - the attempt counter goes back to zero only after the account has stayed connected
//     for reconnectHealthy (2 min), so a link that drops again within seconds keeps
//     escalating the delay instead of hammering WhatsApp;
//   - reconnecting stops for good (until the admin enables the account again or galah
//     restarts) on events.LoggedOut, events.ClientOutdated, events.StreamReplaced,
//     events.TemporaryBan, events.ConnectFailure and events.ManualLoginReconnect, and
//     when the device was deleted locally;
//   - a pending reconnect is cancelled when the account is disabled, unlinked, replaced by
//     a new pairing, logged out, or the service is closed.
//
// Reconnecting only opens the normal companion-device login socket again; nothing is sent
// to any chat.

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"go.mau.fi/whatsmeow"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/mjoconr/galah/internal/store"
)

// Backoff schedule (before jitter).
var reconnectSteps = []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute}

const (
	reconnectJitter  = 0.20            // each delay is multiplied by a random factor in [0.8, 1.2]
	reconnectHealthy = 2 * time.Minute // connected this long => the link is healthy, backoff starts again at 5 s
	keepAliveDead    = 3 * time.Minute // keepalive unanswered this long => the socket is dead (whatsmeow's own limit)
)

// reconnectBase is the un-jittered delay before reconnect attempt n (0 = first).
func reconnectBase(n int) time.Duration {
	if n < 0 {
		n = 0
	}
	if n >= len(reconnectSteps) {
		n = len(reconnectSteps) - 1
	}
	return reconnectSteps[n]
}

// reconnectDelay is the delay before reconnect attempt n, with +/-20% jitter.
// r is a random number in [0, 1).
func reconnectDelay(n int, r float64) time.Duration {
	f := 1 - reconnectJitter + 2*reconnectJitter*r
	return time.Duration(float64(reconnectBase(n)) * f)
}

// rcTimer is the part of *time.Timer the manager uses (tests replace it).
type rcTimer interface{ Stop() bool }

func realAfter(d time.Duration, f func()) rcTimer { return time.AfterFunc(d, f) }

// reconnectHooks are the manager's dependencies; tests replace them with fakes.
type reconnectHooks struct {
	after   func(d time.Duration, f func()) rcTimer
	rand    func() float64
	connect func(c *whatsmeow.Client) error
}

func (s *Service) hooks() reconnectHooks {
	h := reconnectHooks{after: realAfter, rand: rand.Float64, connect: func(c *whatsmeow.Client) error { return c.Connect() }}
	if s.rc != nil {
		h = *s.rc
	}
	return h
}

// stopAccountTimers cancels a pending reconnect and the healthy-uptime timer (s.mu held).
func (a *acct) stopAccountTimers() {
	if a.rcTimer != nil {
		a.rcTimer.Stop()
		a.rcTimer = nil
	}
	if a.upTimer != nil {
		a.upTimer.Stop()
		a.upTimer = nil
	}
	a.rcSeq++ // a timer that already fired sees a stale sequence and does nothing
	a.rcPending = false
}

// liveAcct returns acc's running state if c is still its client and the service is open (s.mu held).
func (s *Service) liveAcct(acc string, c *whatsmeow.Client) *acct {
	if s.closed || acc == "" || c == nil {
		return nil
	}
	if a := s.accts[acc]; a != nil && a.client == c {
		return a
	}
	return nil
}

// roundDelay is a delay rounded to whole seconds for status text.
func roundDelay(d time.Duration) time.Duration { return d.Round(time.Second) }

// onConnected records a successful login and starts the healthy-uptime timer.
func (s *Service) onConnected(acc string, c *whatsmeow.Client) {
	s.mu.Lock()
	a := s.liveAcct(acc, c)
	if a == nil {
		s.mu.Unlock()
		return
	}
	a.stopAccountTimers()
	a.connected, a.connecting, a.lastErr, a.halted = true, false, "", ""
	seq := a.rcSeq
	a.upTimer = s.hooks().after(reconnectHealthy, func() { s.onHealthy(acc, c, seq) })
	s.mu.Unlock()
}

// onHealthy runs reconnectHealthy after a login: if still connected, the backoff restarts.
func (s *Service) onHealthy(acc string, c *whatsmeow.Client, seq uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.liveAcct(acc, c); a != nil && a.rcSeq == seq && a.connected {
		a.upTimer = nil
		a.rcAttempt = 0
	}
}

// onDisconnected records a lost connection and schedules a reconnect.
func (s *Service) onDisconnected(acc string, c *whatsmeow.Client) {
	s.scheduleReconnect(acc, c, "connection lost", store.AccountDisconnected)
}

// scheduleReconnect plans the next reconnect of acc with backoff, unless reconnecting is
// halted or a reconnect is already planned or running.
func (s *Service) scheduleReconnect(acc string, c *whatsmeow.Client, why, status string) {
	s.mu.Lock()
	a := s.liveAcct(acc, c)
	if a == nil || a.halted != "" {
		s.mu.Unlock()
		return
	}
	if a.upTimer != nil {
		a.upTimer.Stop()
		a.upTimer = nil
		a.rcSeq++
	}
	a.connected, a.connecting = false, false
	if a.rcPending {
		s.mu.Unlock()
		return
	}
	n := a.rcAttempt
	a.rcAttempt++
	dl := reconnectDelay(n, s.hooks().rand())
	reason := fmt.Sprintf("%s; reconnecting in %s", why, roundDelay(dl))
	a.lastErr = reason
	a.rcPending = true
	a.rcSeq++
	seq := a.rcSeq
	a.rcTimer = s.hooks().after(dl, func() { go s.reconnectNow(acc, c, seq) })
	s.mu.Unlock()
	if s.st != nil {
		_ = s.st.SetAccountStatus(s.rootContext(), acc, status, reason)
	}
	s.logf("whatsapp: %s %s", logAcct(acc), reason)
}

// reconnectNow runs when a reconnect timer fires.
func (s *Service) reconnectNow(acc string, c *whatsmeow.Client, seq uint64) {
	s.mu.Lock()
	a := s.liveAcct(acc, c)
	if a == nil || a.rcSeq != seq || !a.rcPending || a.halted != "" {
		s.mu.Unlock()
		return
	}
	a.rcTimer = nil
	a.connecting = true
	a.lastErr = "connection lost; reconnecting"
	s.mu.Unlock()

	err := s.hooks().connect(c)

	s.mu.Lock()
	a = s.liveAcct(acc, c)
	stale := a == nil || a.rcSeq != seq
	halted := a != nil && a.halted != ""
	if a != nil && a.rcSeq == seq {
		a.rcPending = false
	}
	s.mu.Unlock()
	if stale {
		if err == nil && (a == nil || halted) {
			c.Disconnect() // disabled, unlinked, closed or halted while connecting
		}
		return
	}

	switch {
	case err == nil:
		// Logged in later: events.Connected. If the login is refused, the matching event halts or reschedules.
	case errors.Is(err, whatsmeow.ErrAlreadyConnected):
		s.updateAcct(acc, c, func(a *acct) { a.connecting = false })
	case errors.Is(err, wastore.ErrDeviceDeleted):
		s.haltReconnect(acc, c, "session removed: pair this account again", "")
	default:
		s.scheduleReconnect(acc, c, "reconnect failed: "+err.Error(), store.AccountDisconnected)
	}
}

// haltReconnect stops reconnecting acc until the admin enables it again or galah restarts.
// status "" leaves the stored status as it is.
func (s *Service) haltReconnect(acc string, c *whatsmeow.Client, reason, status string) {
	s.mu.Lock()
	a := s.liveAcct(acc, c)
	if a == nil {
		s.mu.Unlock()
		return
	}
	a.stopAccountTimers()
	a.connected, a.connecting = false, false
	a.halted, a.lastErr = reason, reason
	s.mu.Unlock()
	if status != "" && s.st != nil {
		_ = s.st.SetAccountStatus(s.rootContext(), acc, status, reason)
	}
	s.logf("whatsapp: %s %s", logAcct(acc), reason)
}

// onConnectRefused handles connection problems that whatsmeow reports without a later
// events.Disconnected and without reconnecting itself.
func (s *Service) onConnectRefused(acc string, c *whatsmeow.Client, evt any) bool {
	switch e := evt.(type) {
	case *events.ClientOutdated:
		s.haltReconnect(acc, c, "client outdated; update galah", store.AccountDisconnected)
	case *events.StreamReplaced:
		s.haltReconnect(acc, c, "replaced by another connection of the same device; not reconnecting", store.AccountDisconnected)
	case *events.TemporaryBan:
		why := "temporarily banned by WhatsApp"
		if e.Expire > 0 {
			why += fmt.Sprintf(" for %s", e.Expire)
		}
		s.haltReconnect(acc, c, why+"; not reconnecting", store.AccountDisconnected)
	case *events.ConnectFailure:
		s.haltReconnect(acc, c, fmt.Sprintf("connect failure: %v; not reconnecting", e.Reason), store.AccountDisconnected)
	case *events.ManualLoginReconnect:
		s.haltReconnect(acc, c, "WhatsApp asked for a reconnect after login; restart galah or disable and enable this account", store.AccountDisconnected)
	default:
		return false
	}
	return true
}

// onKeepAliveTimeout replaces whatsmeow's keepalive watchdog, which only runs while its
// auto-reconnect is enabled: a socket that has not answered keepalives for keepAliveDead
// is dropped, and the events.Disconnected that follows schedules a reconnect.
func (s *Service) onKeepAliveTimeout(acc string, c *whatsmeow.Client, e *events.KeepAliveTimeout) {
	if time.Since(e.LastSuccess) <= keepAliveDead {
		return
	}
	s.mu.Lock()
	a := s.liveAcct(acc, c)
	live := a != nil && a.halted == ""
	s.mu.Unlock()
	if live {
		s.logf("whatsapp: %s keepalive unanswered since %s: dropping the dead connection", logAcct(acc), e.LastSuccess.Format(time.TimeOnly))
		c.ResetConnection()
	}
}
