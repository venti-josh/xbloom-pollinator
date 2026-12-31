package brewlog

import "math"

// The machine reports one state for a whole brew and does not announce its
// pours, so they are read from the water weight, which only ever rises.
const (
	rise     = 0.5  // grams: less is noise
	quietMS  = 2500 // without a rise for this long a pour is over
	leastG   = 5.0  // grams: less is a drip and no pour
	usual    = 3.0  // grams a second; it pours 3.0 to 3.5 ml
	fastest  = 3.6  // grams a second
	resetG   = 2.0  // a fall by more is a new count
	denseMS  = 1000 // readings closer than this need no guess in between
	msPerSec = 1000.0
)

// Derive works out what a brew was from its samples. partway says that it was
// running already when the first one came.
//
// Where readings are missing nothing is made up. A gap is part of one pour if
// the water that ran in it left no time for a pause. If it could hide a pause or a
// whole pour, the pours beside it are Partial and its water is MissedG.
func Derive(s Samples, partway bool) Derived {
	d := Derived{Pours: []Pour{}}
	if n := len(s.Cup); n > 0 {
		d.CupG = s.Cup[n-1].G
	}
	if len(s.Water) == 0 {
		return d
	}

	var (
		open     *Pour            // the one that is running; Grams is what had run before it
		level    = s.Water[0].G   // what had run at the last rise
		early    = level          // had run before the first reading
		before   = s.Water[0]     // the reading before
		offset   float64          // from before the count began again
		seenFrom int64            // the end of the last gap that hides something
		unknown  = map[int]bool{} // pours after which the pause is not known
	)
	seenFrom = -quietMS
	end := func() {
		if open == nil {
			return
		}
		if open.Grams = level - open.Grams; open.Grams >= leastG || open.Partial {
			d.Pours = append(d.Pours, *open)
		}
		open = nil
	}
	hidden := func(grams float64, until int64) {
		d.MissedG += grams
		if n := len(d.Pours); n > 0 {
			unknown[n-1] = true
		}
		seenFrom = until
	}
	for _, r := range s.Water[1:] {
		g := r.G + offset
		if g < level-resetG {
			if len(d.Pours) == 0 && open == nil { // that was the last brew's total
				level, early, before = r.G, r.G, r
				continue
			}
			offset += level - g // it goes on from there
			g = level
		}
		if g >= level+rise {
			if early >= leastG || early > 0 && partway {
				hidden(early, s.Water[0].MS) // all since then was seen
			} else if early > 0 {
				level = 0 // the beginning of this pour
			}
			early = 0

			ran, gap := g-level, r.MS-before.MS
			canPause := float64(gap)-ran/fastest*msPerSec >= quietMS
			switch {
			case canPause && ran >= leastG:
				if open != nil {
					open.Partial = true
				}
				end()
				hidden(ran, r.MS)
				level, before = g, r
				continue
			case canPause || gap <= quietMS && open != nil && r.MS-open.EndMS > quietMS:
				end()
			}
			if open == nil {
				start := before.MS
				if gap > denseMS || level == 0 && before.G >= rise {
					start = r.MS - int64(ran/usual*msPerSec)
				}
				open = &Pour{StartMS: start, Grams: level, Partial: before.MS-seenFrom < quietMS}
			}
			open.EndMS, level = r.MS, g
		} else if open != nil && r.MS-open.EndMS > quietMS {
			end()
		}
		before = r
	}
	end()

	d.WaterG = max(level, before.G+offset)
	for i := range len(d.Pours) - 1 {
		if !unknown[i] {
			pause := d.Pours[i+1].StartMS - d.Pours[i].EndMS
			d.Pours[i].PauseMS = &pause
		}
	}
	if len(d.Pours) > 0 && !partway && !d.Pours[0].Partial {
		first := max(d.Pours[0].StartMS, 0)
		d.FirstWaterMS = &first
	}
	d.WaterG, d.CupG, d.MissedG = tenth(d.WaterG), tenth(d.CupG), tenth(d.MissedG)
	for i := range d.Pours {
		d.Pours[i].Grams = tenth(d.Pours[i].Grams)
	}
	return d
}

func tenth(g float64) float64 { return math.Round(g*10) / 10 }
