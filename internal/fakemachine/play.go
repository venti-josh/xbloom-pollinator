package fakemachine

import (
	"context"
	"time"
)

const tick = 100 * time.Millisecond

// Run brings the machine to life until ctx ends: weights stream ten times a
// second while the link is up, and a brew goes through grinding, pouring and
// ready to idle by itself, in Behavior.BrewTime. Without Run nothing happens
// unless a frame arrives or SetState or Weigh is called.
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

func (m *Machine) play() {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.flush()

	total := m.behavior.BrewTime
	if total <= 0 {
		total = brewTime
	}
	grind := total / 4 // silent: no state is sent while it grinds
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

	var water, coffee float64
	switch m.state {
	case pouring:
		water = float64(m.waterML) * float64(since-grind) / float64(total-grind)
	case ready:
		water = float64(m.waterML)
	}
	// The grounds keep about twice their weight.
	coffee = max(water-2*float64(m.brewDose), 0)
	m.weigh(water, coffee)
}
