// Package server connects the HTTP API, the log and the state.
package server

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/ydaffe/retention-radar/internal/event"
	"github.com/ydaffe/retention-radar/internal/state"
	"github.com/ydaffe/retention-radar/internal/wal"
)

const (
	readBytes     = 1 << 20
	snapshotBytes = 256 << 20 // also snapshot after this much log, to bound restart time
	maxLag        = 1 << 30   // refuse new data when the state falls this far behind
)

// Options are the settings that tests turn down to reach rare moments quickly.
type Options struct {
	SnapshotEvery time.Duration
	SegmentBytes  int64 // size of one log file
}

// DefaultOptions suit a real service.
var DefaultOptions = Options{SnapshotEvery: 30 * time.Second, SegmentBytes: 64 << 20}

// Engine owns the data. Requests only append to the log; one goroutine reads the
// log and updates the state. Slow work on the state, such as writing a snapshot,
// therefore never makes a game server wait.
type Engine struct {
	log      *wal.Log
	snapshot string
	key      uint64

	mu     sync.RWMutex // guards state; only run writes to it
	state  *state.State
	failed error

	saved   int64 // offset of the last snapshot; used only by run
	stop    chan struct{}
	stopped chan struct{}
}

// OpenEngine loads the snapshot in dir and replays the log from where it ends.
func OpenEngine(dir string, key uint64, opt Options) (*Engine, error) {
	log, err := wal.Open(filepath.Join(dir, "log"), opt.SegmentBytes)
	if err != nil {
		return nil, err
	}
	e := &Engine{log: log, snapshot: filepath.Join(dir, "snapshot"), key: key,
		stop: make(chan struct{}), stopped: make(chan struct{})}
	e.state, err = state.Load(e.snapshot, key)
	if err == nil {
		e.saved = e.state.Offset
		_, _, err = log.Read(e.state.Offset, 1) // fails if the log and snapshot do not meet
	}
	if err != nil {
		log.Close()
		return nil, err
	}
	go e.run(opt.SnapshotEvery)
	return e, nil
}

// Add makes a record durable. It will be counted soon after.
func (e *Engine) Add(r event.Record) error {
	if err := e.Err(); err != nil {
		return err
	}
	if e.Lag() > maxLag {
		return wal.ErrBusy
	}
	return e.log.Append(r.Marshal())
}

// Lag is the number of log bytes that are durable but not yet counted.
func (e *Engine) Lag() int64 {
	end, _ := e.log.End()
	e.mu.RLock()
	defer e.mu.RUnlock()
	return end - e.state.Offset
}

// Err reports a failure that needs a restart.
func (e *Engine) Err() error {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return errors.Join(e.failed, e.log.Err())
}

// View runs f while the state cannot change.
func (e *Engine) View(f func(*state.State)) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	f(e.state)
}

func (e *Engine) run(every time.Duration) {
	defer close(e.stopped)
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		end, changed := e.log.End()
		// Only this goroutine changes the state, so it may read it unlocked.
		if e.state.Offset < end {
			if err := e.applyNext(); err != nil {
				slog.Error("stopped counting", "err", err)
				e.mu.Lock()
				e.failed = err
				e.mu.Unlock()
				return
			}
			if e.state.Offset-e.saved >= snapshotBytes {
				e.save()
			}
			select {
			case <-tick.C:
				e.save()
			default:
			}
			continue
		}
		select {
		case <-changed:
		case <-tick.C:
			e.save()
		case <-e.stop:
			// The log was closed first, so the end cannot move any more.
			if end, _ := e.log.End(); e.state.Offset < end {
				continue
			}
			e.save()
			return
		}
	}
}

func (e *Engine) applyNext() error {
	payloads, next, err := e.log.Read(e.state.Offset, readBytes)
	if err != nil {
		return err
	}
	records := make([]event.Record, len(payloads))
	for i, p := range payloads {
		if records[i], err = event.Unmarshal(p); err != nil {
			return fmt.Errorf("near log offset %d: %w", e.state.Offset, err)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range records {
		e.state.Apply(r, next)
	}
	return nil
}

// save writes a snapshot and then deletes the log before it, in that order. If
// it fails, the log is kept and the next attempt covers the same ground.
func (e *Engine) save() {
	if e.state.Offset == e.saved {
		return
	}
	if err := e.state.Save(e.snapshot, e.key); err != nil {
		slog.Error("could not write a snapshot; keeping the log", "err", err)
		return
	}
	e.saved = e.state.Offset
	if err := e.log.Trim(e.saved); err != nil {
		slog.Error("could not delete old log files", "err", err)
	}
}

// Close counts everything in the log, writes a snapshot and stops.
func (e *Engine) Close() {
	e.log.Close()
	close(e.stop)
	<-e.stopped
}
