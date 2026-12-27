package sim

import (
	"math"
	"math/rand/v2"
	"strconv"

	"github.com/ydaffe/retention-radar/internal/event"
)

// Game describes a made-up game whose update on day BadFrom hurts one platform
// until day FixedOn.
type Game struct {
	Days, NewPlayers int
	BadFrom, FixedOn int
	BadPlatform      event.Platform
	Drop             float64
}

// Demo is the game shown by "radar demo".
var Demo = Game{Days: 64, NewPlayers: 1500, BadFrom: 48, FixedOn: 55, BadPlatform: event.Mobile, Drop: 0.35}

// Version is the game version that is live on a day.
func (g Game) Version(day int) string {
	switch {
	case day >= g.FixedOn:
		return "419"
	case day >= g.BadFrom:
		return "418"
	}
	return strconv.Itoa(401 + day/8*3)
}

// Run calls send with the batches of each day, in order.
func (g Game) Run(rng *rand.Rand, firstDay int32, send func(day int, b event.Batch) error) error {
	mix := []struct {
		platform event.Platform
		share    float64
		day1     float64
	}{{event.Mobile, 0.62, 0.28}, {event.Desktop, 0.27, 0.35}, {event.Console, 0.11, 0.31}}

	visits := make([][]event.Incoming, g.Days)
	player := 0
	for day := range g.Days {
		weekend := (firstDay+int32(day)+3)%7 >= 5
		n := float64(g.NewPlayers) * (1 + 0.05*rng.NormFloat64())
		lift := 0.005 * rng.NormFloat64()
		if weekend {
			n *= 1.4
			lift += 0.015
		}
		for range int(n) {
			player++
			r, kind := rng.Float64(), mix[0]
			for _, m := range mix {
				kind = m
				if r -= m.share; r < 0 {
					break
				}
			}
			for later := 0; later <= 30 && day+later < g.Days; later++ {
				if later > 0 {
					p := (kind.day1 + lift) * math.Pow(float64(later), -0.65)
					if day >= g.BadFrom && day < g.FixedOn && kind.platform == g.BadPlatform {
						p *= 1 - g.Drop
					}
					if rng.Float64() >= p {
						continue
					}
				}
				visits[day+later] = append(visits[day+later], event.Incoming{
					Name: "session_start", Player: strconv.Itoa(player), New: later == 0, Platform: kind.platform.String(),
					TS: event.DayTime(firstDay+int32(day+later)).UnixMilli() + rng.Int64N(86400*1000),
				})
			}
		}
	}
	for day, evs := range visits {
		b := event.Batch{Source: "demo-" + strconv.Itoa(day), Version: g.Version(day)}
		for len(evs) > 0 {
			n := min(len(evs), event.MaxEvents)
			b.Seq++
			b.Events, evs = evs[:n], evs[n:]
			if err := send(day, b); err != nil {
				return err
			}
		}
	}
	return nil
}
