package main

import (
	"math"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// brewed makes up records of brews before now.
func brewed(store *brewlog.Store, lib *library.Library, now time.Time) error {
	get := func(id string) (library.Entry, error) { return lib.Get(id) }
	morning, err := get("morning-v60")
	if err != nil {
		return err
	}
	// The recipe was coarser once.
	coarse := morning.Recipe
	coarse.Grind = 63
	older, err := lib.SaveIf(coarse, morning.Revision, "owner")
	if err != nil {
		return err
	}
	if morning, err = lib.SaveIf(morning.Recipe, older.Revision, "agent:kitchen-helper"); err != nil {
		return err
	}
	light, err := get("ethiopia-light")
	if err != nil {
		return err
	}
	day := func(n int, hour, minute int) time.Time {
		d := now.Local().AddDate(0, 0, -n)
		return time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 12, 0, time.Local)
	}
	for _, b := range []struct {
		at      time.Time
		recipe  *library.Entry
		by      string
		stop    float64 // seconds, if it did not run to its end
		outcome brewlog.Outcome
		verdict brewlog.Verdict
	}{
		{day(6, 8, 4), &older, "owner", 0, brewlog.Finished, brewlog.Verdict{Note: "Sour, and thin at the end. Try it finer.", Rating: 2}},
		{day(5, 8, 11), &older, "owner", 70, brewlog.Cancelled, brewlog.Verdict{}},
		{day(4, 7, 58), &morning, "agent:kitchen-helper", 0, brewlog.Finished, brewlog.Verdict{Note: "Much better. Sweet, a little dry when it cools.", Rating: 4}},
		{day(3, 14, 30), nil, brewlog.AtMachine, 0, brewlog.Finished, brewlog.Verdict{}},
		{day(2, 8, 20), &light, "owner", 95, brewlog.Failed, brewlog.Verdict{}},
		{day(1, 8, 2), &morning, "owner", 0, brewlog.Finished, brewlog.Verdict{Rating: 5}},
	} {
		plan := morning.Recipe
		r := brewlog.Record{Started: b.at, By: b.by, Outcome: b.outcome, Verdict: b.verdict}
		if b.recipe != nil {
			plan = b.recipe.Recipe
			r.Recipe, r.Revision = &plan, b.recipe.Revision
		} else {
			for i, e := range []library.Entry{morning, light, morning} {
				r.Dials = append(r.Dials, brewlog.Dial{Dial: string(rune('A' + i)), Recipe: e.Recipe})
			}
		}
		if r.Outcome == brewlog.Failed {
			r.ErrorCode = 0x0C
		}
		r.Samples = pretend(plan, b.stop)
		last := r.Samples.Water[len(r.Samples.Water)-1].MS
		r.Ended = r.Started.Add(time.Duration(last) * time.Millisecond)
		r.Derived = brewlog.Derive(r.Samples, false)
		if _, err := store.Create(r); err != nil {
			return err
		}
	}
	return nil
}

// pretend is what the machine might say during a brew, up to stop.
func pretend(r recipe.Recipe, stop float64) (s brewlog.Samples) {
	const every = 0.1
	water, cup, wait, pour, left := 0.0, 0.0, 31.0, 0, 0.0
	left = float64(r.Pours[0].VolumeML)
	drained := 0.0
	for t := 0.0; (stop == 0 || t < stop) && drained < 45; t += every {
		switch {
		case wait > 0:
			wait -= every
		case pour < len(r.Pours):
			ran := min(left, 3.05*every)
			water, left = water+ran, left-ran
			if left <= 0 {
				wait = float64(r.Pours[pour].PauseS) + 0.6
				if pour++; pour < len(r.Pours) {
					left = float64(r.Pours[pour].VolumeML)
				}
			}
		default:
			drained += every
		}
		// It drips faster the more stands on the coffee, which keeps some.
		cup += max(water-cup-2.2*r.DoseG, 0) * 0.055 * every
		ms := int64(math.Round(t * 1000))
		s.Water = append(s.Water, brewlog.Reading{MS: ms, G: water})
		s.Cup = append(s.Cup, brewlog.Reading{MS: ms, G: cup})
	}
	return s
}
