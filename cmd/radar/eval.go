package main

import (
	"flag"
	"fmt"
	"io"
	"math/rand/v2"

	"github.com/ydaffe/retention-radar/internal/detect"
	"github.com/ydaffe/retention-radar/internal/sim"
)

const (
	evalDays   = 90
	evalDrop   = 60 // first day of the injected drop
	evalWarmup = 14
)

// runEval measures the detector on simulated games and compares it with the
// rule of thumb "alert when a day is 20% below the last 7 days".
func runEval(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	seed := fs.Uint64("seed", 2, "random seed; the threshold was chosen on seed 1")
	trials := fs.Int("trials", 1000, "simulated games per row")
	z := fs.Float64("z", detect.Default.Z, "standard deviations needed for an alert")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg := detect.Default
	cfg.Z = *z
	rules := []struct {
		name string
		run  func([]detect.Point) []bool
	}{
		{"this detector", func(ps []detect.Point) []bool {
			drops := make([]bool, len(ps))
			for i, r := range detect.Run(ps, cfg) {
				drops[i] = r.Drop
			}
			return drops
		}},
		{"20% below 7-day average", simpleRule},
	}

	fmt.Fprintf(out, "Simulated games, seed %d, %d per number: 30%% day-1 retention, 2 points higher on weekends,\n", *seed, *trials)
	fmt.Fprintf(out, "1 point of random day-to-day movement. A drop is caught if any of its first 3 days is flagged.\n\n")
	fmt.Fprintln(out, "| Rule | New players a day | False alarms per 100 normal days | 10% drop caught | 20% drop caught | 30% drop caught |")
	fmt.Fprintln(out, "|---|---|---|---|---|---|")
	for _, rule := range rules {
		for _, players := range []int{300, 1000, 5000} {
			base := sim.Series{Days: evalDays, Players: players, Rate: 0.30, Weekend: 0.02, Wobble: 0.01, DropAt: -1}
			rng := rand.New(rand.NewPCG(*seed, uint64(players)))
			alarms := 0
			for range *trials {
				for _, d := range rule.run(base.Points(rng))[evalWarmup:] {
					if d {
						alarms++
					}
				}
			}
			fmt.Fprintf(out, "| %s | %d | %.2f |", rule.name, players, 100*float64(alarms)/float64(*trials*(evalDays-evalWarmup)))
			for _, size := range []float64{0.1, 0.2, 0.3} {
				s := base
				s.DropAt, s.Drop = evalDrop, size
				caught := 0
				for range *trials {
					d := rule.run(s.Points(rng))
					if d[evalDrop] || d[evalDrop+1] || d[evalDrop+2] {
						caught++
					}
				}
				fmt.Fprintf(out, " %.0f%% |", 100*float64(caught)/float64(*trials))
			}
			fmt.Fprintln(out)
		}
	}
	return nil
}

func simpleRule(ps []detect.Point) []bool {
	drops := make([]bool, len(ps))
	for i := 7; i < len(ps); i++ {
		k, n := 0, 0
		for _, p := range ps[i-7 : i] {
			k += p.K
			n += p.N
		}
		drops[i] = float64(ps[i].K)/float64(ps[i].N) < 0.8*float64(k)/float64(n)
	}
	return drops
}
