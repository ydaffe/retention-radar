// Package state turns log records into retention numbers. It is a pure function
// of the log: the same records in the same order always give the same state.
package state

import (
	"math/bits"
	"sort"
	"time"

	"github.com/ydaffe/retention-radar/internal/event"
)

const (
	// sourceTTL is how long a silent game server is remembered for duplicate
	// detection. See sweepSources for why this length is safe.
	sourceTTL = event.MaxLateness + event.MaxSkew + time.Hour

	maxNames    = 500 // different event names per day; the rest count as "(other)"
	maxVersions = 2000
	overflow    = "(other)"
)

// Windows are the retention days reported: day 1, day 7 and day 30.
var Windows = [3]int{1, 7, 30}

// player is 32 bytes. Every update is a min, an OR, or a comparison, so events
// from different servers can arrive in any order and give the same result.
type player struct {
	newTS    int64  // earliest event that said this player is new; 0 if none did
	active   uint64 // bit i is set if the player was seen on day base+i
	base     int32  // first day the player was seen
	platform event.Platform
}

func (p *player) see(day int32) {
	if day < p.base {
		p.active <<= uint(p.base - day) // shifts of 64 or more give 0, as wanted
		p.base = day
	}
	if d := day - p.base; d < 64 {
		p.active |= 1 << uint(d)
	}
}

// cohort is the day the player joined. It is unknown for players who were
// already playing before this service was installed: counting them as new would
// fill the first cohorts with loyal players and make every later one look bad.
func (p *player) cohort() (int32, bool) {
	return p.base, p.newTS != 0 && event.Day(p.newTS) == p.base
}

type source struct {
	Seq  uint64 `json:"seq"`
	Seen int64  `json:"seen"`
}

// Counters describe what has been applied so far.
type Counters struct {
	Events           int64 `json:"events"`
	Batches          int64 `json:"batches"`
	DuplicateBatches int64 `json:"duplicate_batches"`
	MissingBatches   int64 `json:"missing_batches"`
}

// State is not safe for concurrent use.
type State struct {
	Offset   int64 // log position after the last applied record
	Counters Counters

	players   map[uint64]player
	sources   map[string]source
	names     map[int32]map[string]int64
	versions  map[string]int32 // first day each game version was seen
	nextSweep int64
}

func New() *State {
	return &State{
		players: map[uint64]player{}, sources: map[string]source{},
		names: map[int32]map[string]int64{}, versions: map[string]int32{},
	}
}

// Apply adds one record. next is the log offset that follows it.
func (s *State) Apply(r event.Record, next int64) {
	s.Offset = next
	if r.Kind == event.KindErase {
		delete(s.players, r.Player)
		return
	}
	s.sweepSources(r.Received)

	// A server sends batch n+1 only after batch n was acknowledged or given
	// up on, so any number at or below the last one is a retry that was
	// already counted. One number per server is all this needs to remember.
	src := s.sources[r.Source]
	src.Seen = max(src.Seen, r.Received)
	if r.Seq <= src.Seq {
		s.sources[r.Source] = src
		s.Counters.DuplicateBatches++
		return
	}
	s.Counters.MissingBatches += int64(r.Seq - src.Seq - 1)
	src.Seq = r.Seq
	s.sources[r.Source] = src
	s.Counters.Batches++
	s.Counters.Events += int64(len(r.Events))

	for _, e := range r.Events {
		day := event.Day(e.TS)
		s.countName(day, e.Name)
		s.seeVersion(r.Version, day)

		p, known := s.players[e.Player]
		if !known {
			p.base = day
		}
		p.see(day)
		if e.New && (p.newTS == 0 || e.TS < p.newTS || (e.TS == p.newTS && e.Platform < p.platform)) {
			p.newTS, p.platform = e.TS, e.Platform
		}
		s.players[e.Player] = p
	}
}

// sweepSources forgets servers that have been silent for sourceTTL.
//
// This cannot let a duplicate through. Every event in a batch was stamped no
// later than MaxSkew after the batch first arrived, and the server was last
// seen at or after that moment. A copy that arrives more than sourceTTL later
// therefore holds only events older than MaxLateness, and those are refused
// before they reach the log. The spare hour covers small clock corrections.
func (s *State) sweepSources(now int64) {
	if now < s.nextSweep {
		return
	}
	s.nextSweep = now + time.Hour.Milliseconds()
	for id, src := range s.sources {
		if src.Seen < now-sourceTTL.Milliseconds() {
			delete(s.sources, id)
		}
	}
}

func (s *State) countName(day int32, name string) {
	m := s.names[day]
	if m == nil {
		m = map[string]int64{}
		s.names[day] = m
	}
	if _, ok := m[name]; !ok && len(m) >= maxNames {
		name = overflow
	}
	m[name]++
}

func (s *State) seeVersion(v string, day int32) {
	if v == "" {
		return
	}
	first, ok := s.versions[v]
	if ok && day < first || !ok && len(s.versions) < maxVersions {
		s.versions[v] = day
	}
}

// Cohort is everyone who joined on one day.
type Cohort struct {
	Day      int32
	Size     int
	Returned [len(Windows)]int
}

// Cohorts returns one series per platform, plus "all", in order of day.
func (s *State) Cohorts() map[string][]Cohort {
	type key struct {
		platform event.Platform
		day      int32
	}
	totals := map[key]*Cohort{}
	const all = event.NumPlatforms
	for _, p := range s.players {
		day, ok := p.cohort()
		if !ok {
			continue
		}
		for _, k := range [2]key{{p.platform, day}, {all, day}} {
			c := totals[k]
			if c == nil {
				c = &Cohort{Day: day}
				totals[k] = c
			}
			c.Size++
			for i, w := range Windows {
				c.Returned[i] += int(p.active >> uint(w) & 1)
			}
		}
	}
	out := map[string][]Cohort{}
	for k, c := range totals {
		name := "all"
		if k.platform != all {
			name = k.platform.String()
		}
		out[name] = append(out[name], *c)
	}
	for _, cs := range out {
		sort.Slice(cs, func(i, j int) bool { return cs[i].Day < cs[j].Day })
	}
	return out
}

// Complete reports whether the day-n return of a cohort is final enough to
// judge: day n must be over, plus an hour for stragglers.
func Complete(day int32, n int, now time.Time) bool {
	return !now.Before(event.DayTime(day + int32(n) + 1).Add(time.Hour))
}

// NewVersions returns the game versions first seen on a day.
func (s *State) NewVersions(day int32) []string {
	var out []string
	for v, d := range s.versions {
		if d == day {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// Players returns the number of players known.
func (s *State) Players() int { return len(s.players) }

// Sources returns the number of game servers remembered.
func (s *State) Sources() int { return len(s.sources) }

// Names returns event counts for a day. The caller must not change the map.
func (s *State) Names(day int32) map[string]int64 { return s.names[day] }

// ActiveDays is the total number of player-days, used in tests and the demo.
func (s *State) ActiveDays() int {
	n := 0
	for _, p := range s.players {
		n += bits.OnesCount64(p.active)
	}
	return n
}
