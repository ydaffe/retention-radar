// Package sim makes up retention data with a known answer, to test the detector
// and to fill the demo. Nothing here comes from a real game.
package sim

import (
	"math"
	"math/rand/v2"

	"github.com/ydaffe/retention-radar/internal/detect"
)

// Series describes a run of daily cohorts.
type Series struct {
	Days    int
	Players int     // average cohort size
	Rate    float64 // usual weekday retention
	Weekend float64 // added on weekends
	Wobble  float64 // day-to-day standard deviation, beyond sampling noise
	DropAt  int     // index of the first day of the drop; negative for none
	Drop    float64 // relative size: 0.2 turns 30% into 24%
}

const firstDay = 20000

// Points draws one random series.
func (s Series) Points(rng *rand.Rand) []detect.Point {
	out := make([]detect.Point, s.Days)
	for i := range out {
		day := int32(firstDay + i)
		n := max(1, int(math.Round(float64(s.Players)*(1+0.15*rng.NormFloat64()))))
		p := s.Rate + s.Wobble*rng.NormFloat64()
		if (day+3)%7 >= 5 { // 1 January 1970 was a Thursday
			p += s.Weekend
		}
		if s.DropAt >= 0 && i >= s.DropAt {
			p *= 1 - s.Drop
		}
		k := 0
		for range n {
			if rng.Float64() < p {
				k++
			}
		}
		out[i] = detect.Point{Day: day, N: n, K: k}
	}
	return out
}
