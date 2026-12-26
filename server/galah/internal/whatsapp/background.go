package whatsapp

// startBackground runs fn in a goroutine that Close, and the store's Close, wait for.
// RecoverForwarded and the admin pages kick the backfill in the background; without this
// a run could still be using the database after it was closed (in tests that showed up
// as "sql: database is closed" or a leftover temp directory during cleanup).
// After Close, or once the store is closed, fn is not started.
func (s *Service) startBackground(fn func()) {
	s.bgMu.Lock()
	if s.bgStop {
		s.bgMu.Unlock()
		return
	}
	s.bg.Add(1)
	hook := !s.bgHooked && s.st != nil
	if hook {
		s.bgHooked = true
	}
	s.bgMu.Unlock()
	if hook && !s.st.BeforeClose(s.waitBackground) {
		s.bg.Done() // the store is already closed
		return
	}
	go func() {
		defer s.bg.Done()
		fn()
	}()
}

// waitBackground blocks until every tracked background run has returned.
func (s *Service) waitBackground() { s.bg.Wait() }

// stopBackground refuses new background runs and waits for the running ones.
func (s *Service) stopBackground() {
	s.bgMu.Lock()
	s.bgStop = true
	s.bgMu.Unlock()
	s.bg.Wait()
}
