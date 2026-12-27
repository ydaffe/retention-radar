// Package detect decides whether a day's retention is unusually low.
//
// It compares each day with a prediction made from the 28 days before it. Two
// kinds of randomness are allowed for: small groups are noisy (binomial noise),
// and real games also move a little from day to day for no clear reason.
// Weekends are corrected for, because players who join on a Saturday behave
// differently from those who join on a Tuesday.
package detect

import (
	"math"
	"time"

	"github.com/ydaffe/retention-radar/internal/event"
)

// Point is one cohort: N players joined and K of them came back.
type Point struct {
	Day  int32
	N, K int
}

// Config holds the thresholds. Default was chosen on simulated data; see
// docs/design.md.
type Config struct {
	Z       float64 // how many standard deviations below the prediction
	MinDrop float64 // smallest relative drop worth an alert
	MinN    int     // smallest cohort to judge or learn from
}

var Default = Config{Z: 3, MinDrop: 0.05, MinN: 100}

// Strict is for the per-platform series. Watching more series gives chance more
// opportunities to raise a false alarm, so each one has to clear a higher bar.
var Strict = Config{Z: 3.5, MinDrop: 0.05, MinN: 100}

const (
	window      = 28 // days to learn from
	pooled      = 3  // days in the second test
	minHistory  = 14 // days needed before judging
	rebaseAfter = 14 // days after which a lasting drop becomes the new normal
)

// Result is a point with its verdict.
type Result struct {
	Point
	Rate     float64
	Judged   bool    // false while there is too little history
	Expected float64 // predicted rate
	Low      float64 // below this, one day alone is a drop
	Z        float64 // standard deviations below the prediction
	Drop     bool
	// Sustained means the day passed on its own but the last three did not.
	Sustained bool
}

// Run judges points, which must be in order of day.
func Run(points []Point, cfg Config) []Result {
	out := make([]Result, len(points))
	excluded := make([]bool, len(points)) // days inside a drop must not teach the baseline
	run := 0
	for i, p := range points {
		r := Result{Point: p}
		if p.N > 0 {
			r.Rate = float64(p.K) / float64(p.N)
		}
		if p.N >= cfg.MinN {
			var base, recent []Point
			for j := i - 1; j >= 0 && points[j].Day > p.Day-pooled; j-- {
				if points[j].N >= cfg.MinN {
					recent = append(recent, points[j])
				}
			}
			for j := i - 1; j >= 0 && points[j].Day >= p.Day-window; j-- {
				if !excluded[j] && points[j].N >= cfg.MinN {
					base = append(base, points[j])
				}
			}
			if len(base) >= minHistory {
				judge(&r, recent, base, cfg)
			}
		}
		out[i] = r
		excluded[i] = r.Drop
		if !r.Drop {
			run = 0
			continue
		}
		if run++; run == rebaseAfter {
			for j := i - run + 1; j <= i; j++ {
				excluded[j] = false
			}
			run = 0
		}
	}
	return out
}

// judge makes two tests. The first looks at the day alone and finds large drops
// at once. The second pools the day with the two before it, which finds smaller
// drops that last, such as those caused by a bad update.
func judge(r *Result, recent, base []Point, cfg Config) {
	b := learn(base, r.Day)
	r.Judged, r.Expected = true, b.rate
	r.Drop, r.Z, r.Low = b.test(cfg, r.Point)
	// Without the check on r.Z, one terrible day would keep the pooled test
	// alarming for two normal days after it.
	if r.Drop || len(recent) < pooled-1 || r.Z < 1 {
		return
	}
	older := base[:0:0]
	for _, p := range base {
		if p.Day < recent[len(recent)-1].Day {
			older = append(older, p)
		}
	}
	if len(older) < minHistory-len(recent) {
		return
	}
	low, _, _ := learn(older, r.Day).test(cfg, append([]Point{r.Point}, recent...)...)
	r.Drop, r.Sustained = low, low
}

// baseline is what past days say about a day of the same kind.
type baseline struct {
	day     int32
	rate    float64
	between float64 // variance between days that sampling noise does not explain
	shift   float64 // weekend rate minus weekday rate
	players float64
	days    float64
}

func learn(base []Point, day int32) baseline {
	b := baseline{day: day, shift: weekendShift(base), days: float64(len(base))}
	rates := make([]float64, len(base))
	var weighted float64
	for i, p := range base {
		rates[i] = b.adjusted(p)
		weighted += rates[i] * float64(p.N)
		b.players += float64(p.N)
	}
	b.rate = min(max(weighted/b.players, 0.001), 0.999)
	var spread, sampling float64
	for i, p := range base {
		spread += (rates[i] - b.rate) * (rates[i] - b.rate)
		sampling += b.rate * (1 - b.rate) / float64(p.N)
	}
	b.between = max(0, spread/(b.days-1)-sampling/b.days)
	return b
}

// adjusted moves a day's rate to the same kind of day, weekday or weekend, as
// the one being judged.
func (b baseline) adjusted(p Point) float64 {
	rate := float64(p.K) / float64(p.N)
	switch {
	case weekend(p.Day) && !weekend(b.day):
		return rate - b.shift
	case !weekend(p.Day) && weekend(b.day):
		return rate + b.shift
	}
	return rate
}

// test pools some days and says whether they are a drop, how many standard
// deviations they are below the prediction, and where the limit was.
func (b baseline) test(cfg Config, days ...Point) (drop bool, z, low float64) {
	var n, weighted float64
	for _, p := range days {
		n += float64(p.N)
		weighted += b.adjusted(p) * float64(p.N)
	}
	// The prediction is uncertain too: it comes from a limited number of days.
	variance := b.rate*(1-b.rate)*(1/n+1/b.players) + b.between*(1/float64(len(days))+1/b.days)
	sd := math.Sqrt(variance)
	low = max(0, min(b.rate-cfg.Z*sd, b.rate*(1-cfg.MinDrop)))
	rate := weighted / n
	return rate < low, (b.rate - rate) / sd, low
}

func weekendShift(base []Point) float64 {
	var k, n, days [2]float64
	for _, b := range base {
		i := 0
		if weekend(b.Day) {
			i = 1
		}
		k[i] += float64(b.K)
		n[i] += float64(b.N)
		days[i]++
	}
	if days[0] < 3 || days[1] < 3 {
		return 0
	}
	return k[1]/n[1] - k[0]/n[0]
}

func weekend(day int32) bool {
	d := event.DayTime(day).Weekday()
	return d == time.Saturday || d == time.Sunday
}

// Incident is a run of days with a drop. One normal day does not end it.
type Incident struct {
	First, Last  int32
	Days         int
	Lost         int // players who would have returned at the expected rate
	Rate, Expect float64
}

// Incidents groups results. The rates are totals over the flagged days.
func Incidents(rs []Result) []Incident {
	var out []Incident
	var k, want, n float64
	for _, r := range rs {
		if !r.Drop {
			continue
		}
		if len(out) == 0 || r.Day-out[len(out)-1].Last > 2 {
			out = append(out, Incident{First: r.Day})
			k, want, n = 0, 0, 0
		}
		in := &out[len(out)-1]
		k += float64(r.K)
		n += float64(r.N)
		want += r.Expected * float64(r.N)
		in.Last = r.Day
		in.Days++
		in.Rate, in.Expect, in.Lost = k/n, want/n, int(math.Round(want-k))
	}
	return out
}
