package fakemachine

import (
	"context"
	"time"
)

const tick = 100 * time.Millisecond

// Run brings the machine to life until ctx ends: weights stream ten times a
// second while the link is up, Behavior.SessionLoading and Nap are followed, and a
// brew goes through grinding, pouring and ready to idle by itself, in
// Behavior.BrewTime. Without Run nothing happens unless a frame arrives or
// SetState or Weigh is called.
func (m *Machine) Run(ctx context.Context) {
	for {
		t := m.clock.NewTimer(tick)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C():
		}
		m.play()
	}
}

// schedule is when, after a brew began, it starts to pour and is ready. No state
// is sent while it grinds.
func (m *Machine) schedule() (pour, done time.Duration) {
	total := m.behavior.BrewTime
	if total <= 0 {
		total = brewTime
	}
	return total / 4, total
}

// placeInBrew sets the clock of the brew to the beginning of a state.
func (m *Machine) placeInBrew(code byte) {
	pour, done := m.schedule()
	var into time.Duration
	switch code {
	case confirm, starting:
	case pouring:
		into = pour
	case ready:
		into = done
	default:
		return
	}
	m.brewSince, m.brewDose = m.clock.Now().Add(-into), m.dose
}

// poured is the water that has run when this part of the time for the pours and
// the pauses between them is over.
func (m *Machine) poured(part float64) (water float64) {
	const perSecond = 3
	length := 0.0
	for i, p := range m.pours {
		if length += float64(p.ml) / perSecond; i < len(m.pours)-1 {
			length += float64(p.pause)
		}
	}
	left := part * length
	for _, p := range m.pours {
		if left <= 0 {
			break
		}
		water += min(left*perSecond, float64(p.ml))
		left -= float64(p.ml)/perSecond + float64(p.pause)
	}
	return water
}

func (m *Machine) play() {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.flush()

	for len(m.unasked) > 0 && !m.clock.Now().Before(m.unasked[0].at) {
		code := m.idle()
		if m.unasked[0].loading {
			code = loading
		}
		m.send(machineState, 0xC1, code, 0, 0, 0)
		m.unasked = m.unasked[1:]
	}

	grind, total := m.schedule()
	since := m.clock.Now().Sub(m.brewSince)
	switch {
	case m.state == confirm && !m.behavior.CommitWaits && since >= m.behavior.CommitPause:
		m.begin()
	case m.state == starting && since >= grind:
		m.setState(pouring)
	case m.state == pouring && since >= total:
		m.setState(ready)
	case m.state == ready && since >= total+total/4:
		m.setState(m.idle()) // the cup is lifted
	}

	if n := m.behavior.Nap; n > 0 && m.state == m.idle() && m.nap != sleeping && m.clock.Now().Sub(m.alone) >= n {
		m.setNap(m.nap + 1)
	}

	var water, coffee float64
	switch m.state {
	case pouring:
		water = m.poured(float64(since-grind) / float64(total-grind))
	case ready:
		water = float64(m.waterML)
	}
	// The grounds keep about twice their weight.
	coffee = max(water-2*float64(m.brewDose), 0)
	m.weigh(water, coffee)
}
