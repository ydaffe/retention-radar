package state

import (
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ydaffe/retention-radar/internal/event"
)

const day0 = 20000

func at(day int, hour int) int64 {
	return event.DayTime(int32(day)).Add(time.Duration(hour) * time.Hour).UnixMilli()
}

func batch(src string, seq uint64, evs ...event.Event) event.Record {
	received := int64(0)
	for _, e := range evs {
		received = max(received, e.TS)
	}
	return event.Record{Kind: event.KindBatch, Received: received, Source: src, Seq: seq, Version: "1", Events: evs}
}

func ev(player uint64, day, hour int, isNew bool) event.Event {
	return event.Event{Name: "session_start", Player: player, TS: at(day, hour), New: isNew, Platform: event.Mobile}
}

func all(s *State) []Cohort { return s.Cohorts()["all"] }

func TestRetentionByCalendarDay(t *testing.T) {
	s := New()
	s.Apply(batch("a", 1,
		ev(1, day0, 23, true), ev(1, day0+1, 0, false), // back an hour later, but on the next day
		ev(2, day0, 1, true), ev(2, day0, 20, false), // back on the same day only
		ev(3, day0, 5, true), ev(3, day0+7, 5, false),
		ev(4, day0, 5, true), ev(4, day0+30, 5, false),
	), 1)
	want := []Cohort{{Day: day0, Size: 4, Returned: [3]int{1, 1, 1}}}
	if got := all(s); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestPlayersFromBeforeInstallAreNotACohort(t *testing.T) {
	s := New()
	s.Apply(batch("a", 1, ev(1, day0, 1, false), ev(1, day0+1, 1, false)), 1)
	// A game can wrongly report an old player as new, for example when its
	// save data fails to load. The earlier visit shows that it is wrong.
	s.Apply(batch("a", 2, ev(1, day0+5, 1, true)), 2)
	if got := all(s); len(got) != 0 {
		t.Errorf("got cohorts %+v, want none", got)
	}
}

func TestRetriesCountOnceAndGapsAreReported(t *testing.T) {
	s := New()
	b := batch("a", 1, ev(1, day0, 1, true))
	s.Apply(b, 1)
	s.Apply(b, 2)
	s.Apply(batch("a", 4, ev(2, day0, 2, true)), 3)
	s.Apply(batch("b", 1, ev(3, day0, 2, true)), 4)
	want := Counters{Events: 3, Batches: 3, DuplicateBatches: 1, MissingBatches: 2}
	if s.Counters != want {
		t.Errorf("counters = %+v, want %+v", s.Counters, want)
	}
	if n := s.Names(day0)["session_start"]; n != 3 {
		t.Errorf("counted %d events, want 3", n)
	}
}

func TestSilentServersAreForgottenOnlyWhenSafe(t *testing.T) {
	s := New()
	s.Apply(batch("a", 1, ev(1, day0, 0, true)), 1)
	s.Apply(batch("b", 1, ev(2, day0+2, 0, true)), 2) // 48 hours later: "a" could still retry
	if s.Sources() != 2 {
		t.Fatal("forgot a server that could still send a duplicate")
	}
	s.Apply(batch("b", 2, ev(2, day0+2, 3, false)), 3)
	if s.Sources() != 1 {
		t.Fatal("kept a server that can no longer send one")
	}
}

// Batches from different servers may interleave in any way.
func TestOrderBetweenServersDoesNotMatter(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	perServer := make([][]event.Record, 6)
	for i := range perServer {
		for seq := range 20 {
			var evs []event.Event
			for range 10 {
				e := ev(rng.Uint64N(60), day0+rng.IntN(40), rng.IntN(24), rng.IntN(4) == 0)
				e.Platform = event.Platform(rng.IntN(int(event.NumPlatforms)))
				evs = append(evs, e)
			}
			b := batch(string(rune('a'+i)), uint64(seq+1), evs...)
			b.Received = at(day0+40, 0)
			perServer[i] = append(perServer[i], b)
		}
	}
	run := func() *State {
		next := make([]int, len(perServer))
		s := New()
		for left := 6 * 20; left > 0; {
			i := rng.IntN(len(perServer))
			if next[i] == 20 {
				continue
			}
			s.Apply(perServer[i][next[i]], 0)
			next[i]++
			left--
		}
		return s
	}
	want := run()
	for range 50 {
		if got := run(); !reflect.DeepEqual(got, want) {
			t.Fatal("a different order gave a different state")
		}
	}
}

func TestErase(t *testing.T) {
	s := New()
	s.Apply(batch("a", 1, ev(1, day0, 1, true), ev(2, day0, 1, true)), 1)
	s.Apply(event.Record{Kind: event.KindErase, Player: 1}, 2)
	if s.Players() != 1 || all(s)[0].Size != 1 || s.Offset != 2 {
		t.Errorf("players = %d, cohort = %+v", s.Players(), all(s))
	}
}

func TestComplete(t *testing.T) {
	due := event.DayTime(day0 + 2).Add(time.Hour)
	if Complete(day0, 1, due.Add(-time.Second)) || !Complete(day0, 1, due) {
		t.Error("day 1 must be judged one hour after it ends")
	}
}

func TestSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot")
	empty, err := Load(path, 7)
	if err != nil || empty.Offset != 0 {
		t.Fatalf("missing snapshot: %v", err)
	}
	s := New()
	s.Apply(batch("a", 3, ev(1, day0, 1, true), ev(1<<63, day0+1, 1, false)), 99)
	if err := s.Save(path, 7); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path, 7)
	if err != nil || !reflect.DeepEqual(got, s) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, s)
	}
	if _, err := Load(path, 8); !errors.Is(err, ErrWrongKey) {
		t.Errorf("wrong key: err = %v", err)
	}
	data, _ := os.ReadFile(path)
	for i := range data {
		bad := append([]byte(nil), data...)
		bad[i] ^= 0x10
		os.WriteFile(path, bad, 0o644)
		if _, err := Load(path, 7); err == nil {
			t.Fatalf("accepted a snapshot with byte %d changed", i)
		}
	}
	os.WriteFile(path, data[:len(data)-1], 0o644)
	if _, err := Load(path, 7); err == nil {
		t.Error("accepted a truncated snapshot")
	}
}
