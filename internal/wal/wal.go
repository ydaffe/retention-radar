// Package wal is an append-only log on disk. Append returns only after the data
// has been fsynced, so an acknowledged record survives a crash.
//
// Many callers share one fsync ("group commit"): while one write is being
// synced, new records queue up and go out together in the next one.
package wal

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
)

const (
	header     = 8 // length and CRC-32C, four bytes each
	maxPayload = 4 << 20
	maxGroup   = 4 << 20
	queueSize  = 1024
)

var (
	// ErrBusy means the queue is full. The caller should tell the client to
	// slow down rather than let requests pile up in memory.
	ErrBusy = errors.New("log queue is full")
	// ErrClosed means the log was shut down.
	ErrClosed = errors.New("log is closed")

	table = crc32.MakeTable(crc32.Castagnoli)
)

type request struct {
	frame []byte
	done  chan error
}

// Log is safe for concurrent use.
type Log struct {
	dir      string
	segBytes int64
	sync     func(*os.File) error // replaced in tests

	closeMu sync.RWMutex
	closed  bool
	queue   chan request
	stopped chan struct{}

	mu      sync.Mutex
	starts  []int64       // first offset of each segment, ascending
	end     int64         // everything before this offset is durable
	changed chan struct{} // closed and replaced whenever end moves
	failed  error

	file *os.File // used only by the writer goroutine
}

// Open recovers the log in dir. Data after the last valid record in the newest
// segment is an interrupted write that was never acknowledged: it is moved to a
// ".torn" file. Damage anywhere else is an error, because it means that
// acknowledged data is gone.
func Open(dir string, segBytes int64) (*Log, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	l := &Log{
		dir: dir, segBytes: segBytes, sync: (*os.File).Sync,
		queue: make(chan request, queueSize), stopped: make(chan struct{}), changed: make(chan struct{}),
	}
	names, err := filepath.Glob(filepath.Join(dir, "*.log"))
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		var start int64
		if _, err := fmt.Sscanf(filepath.Base(n), "%d.log", &start); err != nil {
			return nil, fmt.Errorf("unexpected file %s", n)
		}
		l.starts = append(l.starts, start)
	}
	sort.Slice(l.starts, func(i, j int) bool { return l.starts[i] < l.starts[j] })
	if len(l.starts) == 0 {
		if err := l.rotate(0); err != nil {
			return nil, err
		}
	} else if err := l.recover(); err != nil {
		return nil, err
	}
	go l.write()
	return l, nil
}

func (l *Log) path(start int64) string { return filepath.Join(l.dir, fmt.Sprintf("%020d.log", start)) }

func (l *Log) recover() error {
	for i, start := range l.starts {
		data, err := os.ReadFile(l.path(start))
		if err != nil {
			return err
		}
		_, valid := frames(data)
		if i < len(l.starts)-1 {
			if valid != len(data) || start+int64(valid) != l.starts[i+1] {
				return fmt.Errorf("log segment %s is damaged at byte %d", l.path(start), valid)
			}
			continue
		}
		f, err := os.OpenFile(l.path(start), os.O_RDWR, 0o644)
		if err != nil {
			return err
		}
		if valid != len(data) {
			slog.Warn("cut an incomplete write off the log", "bytes", len(data)-valid, "segment", start)
			if err := os.WriteFile(l.path(start)+".torn", data[valid:], 0o644); err != nil {
				return err
			}
			if err := f.Truncate(int64(valid)); err != nil {
				return err
			}
			if err := f.Sync(); err != nil {
				return err
			}
		}
		if _, err := f.Seek(int64(valid), io.SeekStart); err != nil {
			return err
		}
		l.file, l.end = f, start+int64(valid)
	}
	return nil
}

// frames splits data into payloads and reports how many bytes were valid.
func frames(data []byte) (payloads [][]byte, valid int) {
	for len(data)-valid >= header {
		n := int(binary.BigEndian.Uint32(data[valid:]))
		sum := binary.BigEndian.Uint32(data[valid+4:])
		// A zero length is refused so that a run of zero bytes, which a power
		// cut can leave behind, is not read as valid empty records.
		if n == 0 || n > maxPayload || valid+header+n > len(data) {
			break
		}
		p := data[valid+header : valid+header+n]
		if crc32.Checksum(p, table) != sum {
			break
		}
		payloads = append(payloads, p)
		valid += header + n
	}
	return payloads, valid
}

// Append writes one record and returns once it is durable.
func (l *Log) Append(payload []byte) error {
	if len(payload) == 0 || len(payload) > maxPayload {
		return errors.New("record size out of range")
	}
	frame := make([]byte, header, header+len(payload))
	binary.BigEndian.PutUint32(frame, uint32(len(payload)))
	binary.BigEndian.PutUint32(frame[4:], crc32.Checksum(payload, table))
	r := request{frame: append(frame, payload...), done: make(chan error, 1)}

	l.closeMu.RLock()
	if l.closed {
		l.closeMu.RUnlock()
		return ErrClosed
	}
	select {
	case l.queue <- r:
		l.closeMu.RUnlock()
	default:
		l.closeMu.RUnlock()
		return ErrBusy
	}
	return <-r.done
}

func (l *Log) write() {
	defer close(l.stopped)
	for first := range l.queue {
		group := []request{first}
		buf := first.frame
	fill:
		for len(buf) < maxGroup {
			select {
			case r, ok := <-l.queue:
				if !ok {
					break fill
				}
				group = append(group, r)
				buf = append(buf, r.frame...)
			default:
				break fill
			}
		}
		err := l.commit(buf)
		for _, r := range group {
			r.done <- err
		}
	}
	if l.file != nil {
		l.file.Close()
	}
}

func (l *Log) commit(buf []byte) error {
	if err := l.Err(); err != nil {
		return err
	}
	err := l.writeAndSync(buf)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		// After a failed fsync the kernel may have dropped the data while
		// marking it clean, so trying again could "succeed" and still lose it.
		// The only safe move is to stop, and recover from disk on restart.
		l.failed = fmt.Errorf("log stopped after a disk error: %w", err)
		return l.failed
	}
	l.end += int64(len(buf))
	close(l.changed)
	l.changed = make(chan struct{})
	return nil
}

func (l *Log) writeAndSync(buf []byte) error {
	l.mu.Lock()
	end, start := l.end, l.starts[len(l.starts)-1]
	l.mu.Unlock()
	if end-start >= l.segBytes {
		if err := l.rotate(end); err != nil {
			return err
		}
	}
	if _, err := l.file.Write(buf); err != nil {
		return err
	}
	return l.sync(l.file)
}

func (l *Log) rotate(start int64) error {
	f, err := os.OpenFile(l.path(start), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	if err := SyncDir(l.dir); err != nil {
		f.Close()
		return err
	}
	if l.file != nil {
		l.file.Close()
	}
	l.file = f
	l.mu.Lock()
	l.starts = append(l.starts, start)
	l.mu.Unlock()
	return nil
}

// SyncDir makes a created or renamed file name durable. Windows cannot fsync a
// directory, and NTFS journals names itself.
func SyncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Err reports the disk error that stopped the log, if any.
func (l *Log) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failed
}

// End returns the offset after the last durable record, and a channel that is
// closed when it moves.
func (l *Log) End() (int64, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.end, l.changed
}

// Read returns the durable records that start at off, about max bytes of them,
// and the offset to continue from. It returns nothing at the end of the log.
func (l *Log) Read(off int64, max int) ([][]byte, int64, error) {
	l.mu.Lock()
	end := l.end
	i := sort.Search(len(l.starts), func(i int) bool { return l.starts[i] > off }) - 1
	if off > end || i < 0 {
		l.mu.Unlock()
		return nil, off, fmt.Errorf("offset %d is outside the log", off)
	}
	start, stop := l.starts[i], end
	if i+1 < len(l.starts) {
		stop = l.starts[i+1]
	}
	l.mu.Unlock()
	if off == end {
		return nil, off, nil
	}

	f, err := os.Open(l.path(start))
	if err != nil {
		return nil, off, err
	}
	defer f.Close()
	// One record can be larger than max, so always leave room for the largest.
	size := min(stop-off, int64(max+header+maxPayload))
	buf := make([]byte, size)
	if _, err := f.ReadAt(buf, off-start); err != nil {
		return nil, off, err
	}
	payloads, valid := frames(buf)
	if len(payloads) == 0 {
		return nil, off, fmt.Errorf("log is damaged at offset %d", off)
	}
	return payloads, off + int64(valid), nil
}

// Trim deletes segments that lie entirely before off.
func (l *Log) Trim(off int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(l.starts) > 1 && l.starts[1] <= off {
		if err := os.Remove(l.path(l.starts[0])); err != nil {
			return err
		}
		l.starts = l.starts[1:]
	}
	return nil
}

// Close finishes queued writes and stops the log.
func (l *Log) Close() {
	l.closeMu.Lock()
	if !l.closed {
		l.closed = true
		close(l.queue)
	}
	l.closeMu.Unlock()
	<-l.stopped
}
