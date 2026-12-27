package detect_test

import (
	"math/rand/v2"
	"testing"

	"github.com/ydaffe/retention-radar/internal/detect"
	"github.com/ydaffe/retention-radar/internal/sim"
)

func rng(seed uint64) *rand.Rand { return rand.New(rand.NewPCG(seed, 0)) }

func steady(days, n, k int) []detect.Point {
	out := make([]detect.Point, days)
	for i := range out {
		out[i] = detect.Point{Day: int32(20000 + i), N: n, K: k}
	}
	return out
}

func TestNeedsHistoryAndPlayers(t *testing.T) {
	pts := steady(20, 1000, 300)
	pts[13].K, pts[14].K = 0, 0
	rs := detect.Run(pts, detect.Default)
	if rs[13].Judged || !rs[14].Judged {
		t.Error("judging must start after 14 days of history")
	}
	pts = append(steady(20, 1000, 300), detect.Point{Day: 20020, N: 50, K: 0})
	if detect.Run(pts, detect.Default)[20].Judged {
		t.Error("judged a cohort of 50 players")
	}
	detect.Run([]detect.Point{{Day: 1}}, detect.Default) // an empty cohort must not divide by zero
}

func TestFindsAClearDropAndItsSize(t *testing.T) {
	pts := steady(40, 2000, 600)
	for i := 30; i < 34; i++ {
		pts[i].K = 450
	}
	in := detect.Incidents(detect.Run(pts, detect.Default))
	if len(in) != 1 || in[0].First != 20030 || in[0].Last != 20033 || in[0].Lost != 600 {
		t.Fatalf("incidents = %+v", in)
	}
}

func TestIgnoresIncreases(t *testing.T) {
	pts := steady(30, 2000, 600)
	pts[25].K = 1200
	if in := detect.Incidents(detect.Run(pts, detect.Default)); len(in) != 0 {
		t.Errorf("incidents = %+v", in)
	}
}

// A drop must not drag the baseline down and hide itself, but one that lasts
// has to become the new normal in the end.
func TestLastingDrop(t *testing.T) {
	pts := steady(90, 2000, 600)
	for i := 30; i < 90; i++ {
		pts[i].K = 450
	}
	rs := detect.Run(pts, detect.Default)
	for i := 30; i < 44; i++ {
		if !rs[i].Drop {
			t.Fatalf("day %d of the drop was missed", i-30)
		}
	}
	for i := 60; i < 90; i++ {
		if rs[i].Drop {
			t.Fatalf("still alerting on day %d of the drop", i-30)
		}
	}
}

func TestWeekendsAreNotDrops(t *testing.T) {
	s := sim.Series{Days: 120, Players: 20000, Rate: 0.30, Weekend: -0.04, Wobble: 0.002, DropAt: -1}
	for seed := range uint64(20) {
		if in := detect.Incidents(detect.Run(s.Points(rng(seed)), detect.Default)); len(in) > 1 {
			t.Errorf("seed %d: %d false alarms on a normal weekly pattern", seed, len(in))
		}
	}
}

func TestFindsASmallDropThatLasts(t *testing.T) {
	pts := steady(40, 1000, 300)
	for i := 30; i < 33; i++ {
		pts[i].K = 262
	}
	rs := detect.Run(pts, detect.Default)
	if rs[30].Drop || !rs[32].Drop || !rs[32].Sustained {
		t.Errorf("day 1: %+v\nday 3: %+v", rs[30], rs[32])
	}
	if rs[33].Drop {
		t.Error("still alarming on the first normal day")
	}
}
