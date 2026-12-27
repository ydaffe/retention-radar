package event

import (
	"encoding/binary"
	"errors"
)

// Kind says what a log record does.
type Kind uint8

const (
	KindBatch Kind = 1 // add events
	KindErase Kind = 2 // forget one player, for data deletion requests
)

// Record is one entry in the log. Replaying the same records in the same order
// always gives the same state, so a Record carries everything that depends on
// the outside world, including the time it was received.
type Record struct {
	Kind     Kind
	Received int64
	Source   string
	Seq      uint64
	Version  string
	Events   []Event
	Player   uint64 // KindErase only
}

// Event is an accepted event. Player is already hashed.
type Event struct {
	Name     string
	Player   uint64
	TS       int64
	New      bool
	Platform Platform
}

var errCorrupt = errors.New("corrupt record")

// Marshal encodes a record. The log adds its own length and checksum.
func (r Record) Marshal() []byte {
	b := make([]byte, 0, 64+len(r.Events)*32)
	b = append(b, byte(r.Kind))
	b = binary.AppendVarint(b, r.Received)
	if r.Kind == KindErase {
		return binary.BigEndian.AppendUint64(b, r.Player)
	}
	b = appendText(b, r.Source)
	b = binary.AppendUvarint(b, r.Seq)
	b = appendText(b, r.Version)
	b = binary.AppendUvarint(b, uint64(len(r.Events)))
	for _, e := range r.Events {
		b = appendText(b, e.Name)
		b = binary.BigEndian.AppendUint64(b, e.Player)
		b = binary.AppendVarint(b, r.Received-e.TS) // small, so it encodes short
		flags := byte(e.Platform) << 1
		if e.New {
			flags |= 1
		}
		b = append(b, flags)
	}
	return b
}

func appendText(b []byte, s string) []byte {
	return append(append(b, byte(len(s))), s...)
}

// Unmarshal decodes a record and rejects anything that Marshal cannot produce.
func Unmarshal(b []byte) (Record, error) {
	d := decoder{b: b}
	r := Record{Kind: Kind(d.byte()), Received: d.varint()}
	switch r.Kind {
	case KindErase:
		r.Player = d.uint64()
	case KindBatch:
		r.Source = d.text()
		r.Seq = d.uvarint()
		r.Version = d.text()
		n := d.uvarint()
		if n > MaxEvents {
			return r, errCorrupt
		}
		r.Events = make([]Event, 0, n)
		for i := uint64(0); i < n && !d.bad; i++ {
			e := Event{Name: d.text(), Player: d.uint64(), TS: r.Received - d.varint()}
			flags := d.byte()
			e.New, e.Platform = flags&1 == 1, Platform(flags>>1)
			if e.Platform >= NumPlatforms {
				return r, errCorrupt
			}
			r.Events = append(r.Events, e)
		}
	default:
		return r, errCorrupt
	}
	if d.bad || len(d.b) != 0 {
		return r, errCorrupt
	}
	return r, nil
}

type decoder struct {
	b   []byte
	bad bool
}

func (d *decoder) take(n int) []byte {
	if d.bad || n > len(d.b) {
		d.bad = true
		return nil
	}
	out := d.b[:n]
	d.b = d.b[n:]
	return out
}

func (d *decoder) byte() byte {
	if b := d.take(1); b != nil {
		return b[0]
	}
	return 0
}

func (d *decoder) uint64() uint64 {
	if b := d.take(8); b != nil {
		return binary.BigEndian.Uint64(b)
	}
	return 0
}

func (d *decoder) text() string { return string(d.take(int(d.byte()))) }

func (d *decoder) uvarint() uint64 {
	v, n := binary.Uvarint(d.b)
	if n <= 0 {
		d.bad = true
		return 0
	}
	d.take(n)
	return v
}

func (d *decoder) varint() int64 {
	v, n := binary.Varint(d.b)
	if n <= 0 {
		d.bad = true
		return 0
	}
	d.take(n)
	return v
}
