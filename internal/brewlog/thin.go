package brewlog

// Row is the last weights in a stretch of time. One that was not read in it is nil.
type Row struct {
	MS         int64
	Water, Cup *float64
}

// Thin returns the weights at most once in every so many milliseconds. Each is a
// reading as it came, and a stretch without one has no row.
func (s Samples) Thin(every int64) []Row {
	rows := []Row{}
	water, cup := s.Water, s.Cup
	for len(water) > 0 || len(cup) > 0 {
		next := int64(-1)
		for _, list := range [][]Reading{water, cup} {
			if len(list) > 0 && (next < 0 || list[0].MS < next) {
				next = list[0].MS
			}
		}
		end := (next/every + 1) * every
		var row Row
		take := func(list []Reading) (rest []Reading, g *float64) {
			for len(list) > 0 && list[0].MS < end {
				v := list[0].G
				g, row.MS = &v, max(row.MS, list[0].MS)
				list = list[1:]
			}
			return list, g
		}
		water, row.Water = take(water)
		cup, row.Cup = take(cup)
		rows = append(rows, row)
	}
	return rows
}
