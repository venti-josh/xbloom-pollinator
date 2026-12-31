package brewlog

import (
	"math"
	"slices"
	"testing"
)

type step struct{ grams, pause float64 }

var fourPours = []step{{45, 37}, {77, 15}, {75, 14}, {75, 0}}

// weights is the water of a made-up brew that begins to pour after lead seconds,
// at 3 g/s, read every so many seconds, for tail seconds after the last pour.
func weights(every, lead, tail float64, pours []step) (list []Reading) {
	at := func(t float64) (g float64) {
		t -= lead
		for _, p := range pours {
			if t <= 0 {
				return g
			}
			g += min(p.grams, t*3)
			t -= p.grams/3 + p.pause
		}
		return g
	}
	end := lead + tail
	for _, p := range pours {
		end += p.grams/3 + p.pause
	}
	for i := 0; float64(i)*every <= end; i++ {
		t := float64(i) * every
		list = append(list, Reading{int64(math.Round(t * 1000)), at(t)})
	}
	return list
}

func whole(list []Reading) []Reading {
	list = slices.Clone(list)
	for i := range list {
		list[i].G = math.Round(list[i].G)
	}
	return list
}

func between(list []Reading, from, to float64) (out []Reading) {
	for _, r := range list {
		if t := float64(r.MS) / 1000; t >= from && t <= to {
			out = append(out, r)
		}
	}
	return out
}

func without(list []Reading, from, to float64) []Reading {
	return slices.DeleteFunc(slices.Clone(list), func(r Reading) bool {
		t := float64(r.MS) / 1000
		return t > from && t < to
	})
}

func wantPours(t *testing.T, d Derived, want []step, grams, seconds float64) {
	t.Helper()
	if len(d.Pours) != len(want) {
		t.Fatalf("%d pours, want %d: %+v", len(d.Pours), len(want), d.Pours)
	}
	for i, p := range d.Pours {
		if math.Abs(p.Grams-want[i].grams) > grams {
			t.Errorf("pour %d = %.1f g, want %.1f", i+1, p.Grams, want[i].grams)
		}
		if i == len(want)-1 {
			if p.PauseMS != nil {
				t.Errorf("the last pour has a pause of %d ms", *p.PauseMS)
			}
			continue
		}
		if p.PauseMS == nil {
			t.Errorf("the pause after pour %d is not known", i+1)
		} else if got := float64(*p.PauseMS) / 1000; math.Abs(got-want[i].pause) > seconds {
			t.Errorf("pause %d = %.1f s, want %.1f", i+1, got, want[i].pause)
		}
	}
}

func TestDeriveFirstSeenInAPause(t *testing.T) {
	var s Samples
	for ms, g := int64(0), 45.0; ms < 40000; ms += 100 {
		if ms >= 10000 && ms < 30000 {
			g += 0.3
		}
		s.Water = append(s.Water, Reading{MS: ms, G: g})
	}
	d := Derive(s, true)
	if len(d.Pours) != 1 || d.Pours[0].Partial || d.MissedG != 45 {
		t.Errorf("derived = %+v", d)
	}
}

func TestDeriveTellsPoursApart(t *testing.T) {
	fine := weights(0.1, 33, 60, fourPours)
	d := Derive(Samples{Water: fine, Cup: []Reading{{1000, 0}, {200000, 231}}}, false)
	wantPours(t, d, fourPours, 0.6, 0.3)
	if d.WaterG != 272 || d.CupG != 231 || d.MissedG != 0 {
		t.Errorf("water %v, cup %v, missed %v", d.WaterG, d.CupG, d.MissedG)
	}
	if d.FirstWaterMS == nil || math.Abs(float64(*d.FirstWaterMS)-33000) > 300 {
		t.Errorf("first water at %v", d.FirstWaterMS)
	}
	for _, p := range d.Pours {
		if p.Partial {
			t.Errorf("partial: %+v", p)
		}
	}

	coarse := Derive(Samples{Water: whole(weights(1, 33, 60, fourPours))}, false)
	wantPours(t, coarse, fourPours, 1.1, 1.5)
}

func TestDeriveShortPause(t *testing.T) {
	pours := []step{{50, 5}, {70, 3}, {60, 0}}
	wantPours(t, Derive(Samples{Water: weights(0.1, 20, 10, pours)}, false), pours, 0.6, 0.3)
}

// The page's log of the first real brew began when 4 g had run.
func TestDeriveFirstReadingJustAfterTheWaterBegan(t *testing.T) {
	seen := between(whole(weights(1, 33, 30, fourPours)), 33.5, 1000)
	d := Derive(Samples{Water: seen}, false)
	wantPours(t, d, fourPours, 1.1, 1.5)
	if d.MissedG != 0 || d.Pours[0].Partial {
		t.Errorf("missed %v g, first pour %+v", d.MissedG, d.Pours[0])
	}
}

func TestDeriveSeenFromPartWay(t *testing.T) {
	all := weights(0.1, 33, 30, fourPours)
	seen := between(all, 90, 1000) // in the second pour
	d := Derive(Samples{Water: seen}, true)
	before := seen[0].G
	if len(d.Pours) != 3 || !d.Pours[0].Partial || d.Pours[1].Partial {
		t.Fatalf("pours = %+v", d.Pours)
	}
	if math.Abs(d.MissedG-before) > 0.1 || math.Abs(d.Pours[0].Grams-(122-before)) > 0.6 {
		t.Errorf("missed %v g, first pour %v g, of %v before", d.MissedG, d.Pours[0].Grams, before)
	}
	if d.WaterG != 272 || d.FirstWaterMS != nil {
		t.Errorf("water %v, first water %v", d.WaterG, d.FirstWaterMS)
	}
}

func TestDeriveReadingsMissing(t *testing.T) {
	all := weights(0.1, 33, 30, fourPours) // pours at 33–48, 85–110.7, 125.7–150.7, 164.7–189.7
	t.Run("inside a pour", func(t *testing.T) {
		d := Derive(Samples{Water: without(all, 90, 96)}, false)
		wantPours(t, d, fourPours, 0.6, 0.3)
		if d.MissedG != 0 || d.Pours[1].Partial {
			t.Errorf("missed %v g, %+v", d.MissedG, d.Pours[1])
		}
	})
	t.Run("inside a pause", func(t *testing.T) {
		wantPours(t, Derive(Samples{Water: without(all, 55, 80)}, false), fourPours, 0.6, 0.3)
	})
	t.Run("over a pause", func(t *testing.T) {
		d := Derive(Samples{Water: without(all, 100, 140)}, false)
		if len(d.Pours) != 4 || !d.Pours[1].Partial || !d.Pours[2].Partial || d.Pours[0].Partial || d.Pours[3].Partial {
			t.Fatalf("pours = %+v", d.Pours)
		}
		if d.Pours[1].PauseMS != nil {
			t.Errorf("a pause nobody saw: %d ms", *d.Pours[1].PauseMS)
		}
		sum := d.MissedG
		for _, p := range d.Pours {
			sum += p.Grams
		}
		if math.Abs(sum-272) > 1 || d.MissedG < 50 || d.WaterG != 272 {
			t.Errorf("sum %v g, missed %v g, water %v g", sum, d.MissedG, d.WaterG)
		}
	})
	t.Run("over a whole pour", func(t *testing.T) {
		d := Derive(Samples{Water: without(all, 60, 120)}, false)
		if len(d.Pours) != 3 || math.Abs(d.MissedG-77) > 1 || d.Pours[0].PauseMS != nil || d.Pours[1].Partial {
			t.Fatalf("missed %v g, pours = %+v", d.MissedG, d.Pours)
		}
	})
}

// The machine can go on showing the last brew's water until the next begins.
func TestDeriveCountStartsAgain(t *testing.T) {
	list := weights(0.1, 33, 30, fourPours)
	for i := range 50 {
		list[i].G = 240
	}
	d := Derive(Samples{Water: list}, false)
	wantPours(t, d, fourPours, 0.6, 0.3)
	if d.WaterG != 272 || d.MissedG != 0 {
		t.Errorf("water %v, missed %v", d.WaterG, d.MissedG)
	}
}

func TestDeriveCancelled(t *testing.T) {
	d := Derive(Samples{Water: between(weights(0.1, 33, 30, fourPours), 0, 95)}, false)
	if len(d.Pours) != 2 || math.Abs(d.Pours[1].Grams-30) > 0.6 || math.Abs(d.WaterG-75) > 0.1 {
		t.Errorf("%+v", d)
	}
}

func TestDeriveNothingToFind(t *testing.T) {
	for name, water := range map[string][]Reading{
		"no readings": nil,
		"no water":    weights(0.1, 60, 0, nil),
		"drips":       {{0, 0}, {1000, 0.4}, {9000, 1.2}, {20000, 2}, {40000, 3.1}},
	} {
		d := Derive(Samples{Water: water}, false)
		if d.Pours == nil || len(d.Pours) != 0 || d.FirstWaterMS != nil {
			t.Errorf("%s: %+v", name, d)
		}
	}
}

func TestDeriveNoiseAndDrips(t *testing.T) {
	list := weights(0.1, 33, 30, fourPours)
	for i := range list {
		list[i].G += 0.15 * float64(i%3)
	}
	last := list[len(list)-1]
	for i := range 20 { // 2 g more, long after
		last = Reading{last.MS + 3000, last.G + 0.1}
		_ = i
		list = append(list, last)
	}
	wantPours(t, Derive(Samples{Water: list}, false), fourPours, 1, 0.5)
}
