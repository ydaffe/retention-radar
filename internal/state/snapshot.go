package state

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"

	"github.com/ydaffe/retention-radar/internal/event"
	"github.com/ydaffe/retention-radar/internal/wal"
)

const (
	magic      = "RRSNAP01"
	playerSize = 8 + 8 + 8 + 4 + 1
)

// ErrWrongKey means that the snapshot was made with another player key.
var ErrWrongKey = errors.New("PLAYER_KEY does not match the stored data")

type snapshotHeader struct {
	Offset    int64                      `json:"offset"`
	Key       uint64                     `json:"key"`
	Counters  Counters                   `json:"counters"`
	Sources   map[string]source          `json:"sources"`
	Names     map[int32]map[string]int64 `json:"names"`
	Versions  map[string]int32           `json:"versions"`
	NextSweep int64                      `json:"next_sweep"`
	Players   int                        `json:"players"`
}

// Save writes the state and the log offset it belongs to as one file, and swaps
// it in with a rename. The numbers and the position in the log can therefore
// never disagree, which is what makes a restart count every record exactly once.
func (s *State) Save(path string, key uint64) (err error) {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(tmp)
		}
	}()
	sum := crc32.NewIEEE()
	w := bufio.NewWriterSize(io.MultiWriter(f, sum), 1<<20)
	head, err := json.Marshal(snapshotHeader{
		Offset: s.Offset, Key: key, Counters: s.Counters, Sources: s.sources,
		Names: s.names, Versions: s.versions, NextSweep: s.nextSweep, Players: len(s.players),
	})
	if err != nil {
		return err
	}
	w.WriteString(magic)
	w.Write(binary.BigEndian.AppendUint32(nil, uint32(len(head))))
	w.Write(head)
	buf := make([]byte, 0, playerSize)
	for id, p := range s.players {
		buf = binary.BigEndian.AppendUint64(buf[:0], id)
		buf = binary.BigEndian.AppendUint64(buf, uint64(p.newTS))
		buf = binary.BigEndian.AppendUint64(buf, p.active)
		buf = binary.BigEndian.AppendUint32(buf, uint32(p.base))
		buf = append(buf, byte(p.platform))
		w.Write(buf)
	}
	if err = w.Flush(); err != nil { // bufio keeps the first write error
		return err
	}
	if _, err = f.Write(sum.Sum(nil)); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	return wal.SyncDir(filepath.Dir(path))
}

// Load reads a snapshot. A missing file gives an empty state.
func Load(path string, key uint64) (*State, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return New(), nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	s, err := read(bufio.NewReaderSize(f, 1<<20), key)
	if err != nil {
		return nil, fmt.Errorf("snapshot %s: %w", path, err)
	}
	return s, nil
}

// summed hashes exactly the bytes that are consumed.
type summed struct {
	r   io.Reader
	sum hash.Hash32
}

func (s summed) full(n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := io.ReadFull(s.r, b)
	s.sum.Write(b)
	return b, err
}

func read(file io.Reader, key uint64) (*State, error) {
	r := summed{file, crc32.NewIEEE()}
	b, err := r.full(len(magic) + 4)
	if err != nil {
		return nil, err
	}
	if string(b[:len(magic)]) != magic {
		return nil, errors.New("not a snapshot file")
	}
	n := binary.BigEndian.Uint32(b[len(magic):])
	if n > 1<<30 {
		return nil, errors.New("damaged header")
	}
	if b, err = r.full(int(n)); err != nil {
		return nil, err
	}
	var h snapshotHeader
	if err := json.Unmarshal(b, &h); err != nil {
		return nil, err
	}
	if h.Key != key {
		return nil, ErrWrongKey
	}
	s := New()
	s.Offset, s.Counters, s.nextSweep = h.Offset, h.Counters, h.NextSweep
	if h.Sources != nil {
		s.sources = h.Sources
	}
	if h.Names != nil {
		s.names = h.Names
	}
	if h.Versions != nil {
		s.versions = h.Versions
	}
	buf := make([]byte, playerSize)
	for range h.Players {
		if _, err := io.ReadFull(r.r, buf); err != nil {
			return nil, err
		}
		r.sum.Write(buf)
		s.players[binary.BigEndian.Uint64(buf)] = player{
			newTS:    int64(binary.BigEndian.Uint64(buf[8:])),
			active:   binary.BigEndian.Uint64(buf[16:]),
			base:     int32(binary.BigEndian.Uint32(buf[24:])),
			platform: event.Platform(buf[28]),
		}
	}
	want := r.sum.Sum32()
	tail := make([]byte, 4)
	if _, err := io.ReadFull(file, tail); err != nil {
		return nil, err
	}
	if binary.BigEndian.Uint32(tail) != want {
		return nil, errors.New("checksum does not match")
	}
	return s, nil
}
