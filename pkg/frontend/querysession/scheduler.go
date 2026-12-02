package querysession

// pageScheduler is guarded by the connection mutex. Metadata starts are
// background work; timeline requests and cursor continuations are interactive.
type pageScheduler struct {
	interactive, background            []func()
	running, runningBackground, streak int
}

func (s *pageScheduler) enqueue(background bool, run func()) {
	if background {
		s.background = append(s.background, run)
	} else {
		s.interactive = append(s.interactive, run)
	}
}

func (s *pageScheduler) dispatch(limit int) {
	backgroundLimit := max(1, limit-1)
	for s.running < limit {
		bg := len(s.background) > 0 && s.runningBackground < backgroundLimit
		fg := len(s.interactive) > 0
		if !bg && !fg {
			return
		}
		q := &s.interactive
		if bg && (!fg || s.streak == 3) {
			q = &s.background
			s.runningBackground++
			s.streak = 0
		} else if bg {
			s.streak++
		}
		run := (*q)[0]
		(*q)[0] = nil
		*q = (*q)[1:]
		s.running++
		run()
	}
}
