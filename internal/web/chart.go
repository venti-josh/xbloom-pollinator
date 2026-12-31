package web

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
)

// chart is the water and the cup's weight over time. The lines are drawn on a
// square of chartSize that is stretched to the width of the page; the words beside
// them are not.
type chart struct {
	Water, Cup       string // paths
	Lines            []tick // grams
	Times            []tick
	WaterEnd, CupEnd string // where the names of the lines go
	Points           string // for script: [[seconds, water, cup], ...]
	Seconds          float64
}

type tick struct{ At, Text string }

const (
	chartSize = 1000
	// blindMS is the longest stretch without a reading that a line is drawn over.
	blindMS = 15000
)

func percent(part float64) string { return strconv.FormatFloat(part*100, 'f', 2, 64) + "%" }

func chartOf(s brewlog.Samples) *chart {
	rows := s.Thin(1000)
	if len(rows) < 2 {
		return nil
	}
	end, top := float64(rows[len(rows)-1].MS), 0.0
	for _, r := range rows {
		for _, g := range []*float64{r.Water, r.Cup} {
			if g != nil {
				top = max(top, *g)
			}
		}
	}
	if end <= 0 {
		return nil
	}
	step := 100.0
	if top <= 150 {
		step = 50
	}
	top = max(math.Ceil(top*1.02/step), 1) * step

	c := &chart{Seconds: end / 1000}
	for g := step; g <= top; g += step {
		c.Lines = append(c.Lines, tick{percent(1 - g/top), fmt.Sprintf("%.0f g", g)})
	}
	every := 30000.0
	for end/every > 5 {
		every *= 2
	}
	for t := every; t < end*0.96; t += every {
		c.Times = append(c.Times, tick{percent(t / end), span(int64(t))})
	}
	line := func(of func(brewlog.Row) *float64) (path, last string) {
		var b strings.Builder
		before := int64(math.MinInt64 / 2)
		for _, r := range rows {
			g := of(r)
			if g == nil {
				continue
			}
			how := "L"
			if r.MS-before > blindMS {
				how = "M"
			}
			fmt.Fprintf(&b, "%s%.1f %.1f", how, float64(r.MS)/end*chartSize, (1-*g/top)*chartSize)
			before, last = r.MS, percent(1-*g/top)
		}
		return b.String(), last
	}
	c.Water, c.WaterEnd = line(func(r brewlog.Row) *float64 { return r.Water })
	c.Cup, c.CupEnd = line(func(r brewlog.Row) *float64 { return r.Cup })

	points := make([][3]any, len(rows))
	for i, r := range rows {
		points[i] = [3]any{float64(r.MS) / 1000, r.Water, r.Cup}
	}
	data, _ := json.Marshal(points)
	c.Points = string(data)
	return c
}

// span is a length of time as a clock shows it.
func span(ms int64) string {
	s := (ms + 500) / 1000
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}
