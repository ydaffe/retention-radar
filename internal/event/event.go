// Package event defines what a game server sends, checks it, and turns it into
// the compact record that is written to the log.
package event

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

const (
	// MaxLateness bounds how old an event may be. Duplicate detection relies on
	// it: see state.sweepSources.
	MaxLateness = 48 * time.Hour
	// MaxSkew allows for game servers whose clocks run slightly ahead.
	MaxSkew = 5 * time.Minute

	MaxEvents = 500
	MaxBody   = 1 << 20 // Roblox's HttpService cannot send more than this.
	maxText   = 64
)

// Platform is stored as one byte. The order is part of the file format, so new
// platforms go at the end.
type Platform uint8

const (
	Other Platform = iota
	Mobile
	Desktop
	Console
	VR
	NumPlatforms
)

var platformNames = [NumPlatforms]string{"other", "mobile", "desktop", "console", "vr"}

func (p Platform) String() string {
	if p < NumPlatforms {
		return platformNames[p]
	}
	return platformNames[Other]
}

// ParsePlatform maps anything unknown to Other, because the value starts out on
// a player's device and cannot be trusted.
func ParsePlatform(s string) Platform {
	for i, n := range platformNames {
		if n == s {
			return Platform(i)
		}
	}
	return Other
}

// Batch is the JSON body of POST /v1/batches. Source and Seq identify it: a
// server numbers its batches 1, 2, 3... and repeats the number when it retries.
type Batch struct {
	Source  string     `json:"source"`
	Seq     uint64     `json:"seq"`
	Version string     `json:"version"`
	Events  []Incoming `json:"events"`
}

// Incoming is one event as sent. TS is Unix time in milliseconds.
type Incoming struct {
	Name     string `json:"name"`
	Player   string `json:"player"`
	TS       int64  `json:"ts"`
	New      bool   `json:"new,omitempty"`
	Platform string `json:"platform,omitempty"`
}

// Rejection explains why one event in an otherwise valid batch was left out.
type Rejection struct {
	Index  int    `json:"index"`
	Reason string `json:"reason"`
}

// Decode reads exactly one JSON batch and checks its shape.
func Decode(r io.Reader) (Batch, error) {
	var b Batch
	dec := json.NewDecoder(r)
	if err := dec.Decode(&b); err != nil {
		return b, fmt.Errorf("invalid JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return b, errors.New("unexpected data after the batch")
	}
	switch {
	case !validText(b.Source):
		return b, fmt.Errorf("source must be 1 to %d bytes", maxText)
	case b.Seq == 0:
		return b, errors.New("seq must start at 1")
	case len(b.Version) > maxText:
		return b, fmt.Errorf("version must be at most %d bytes", maxText)
	case len(b.Events) == 0:
		return b, errors.New("events must not be empty")
	case len(b.Events) > MaxEvents:
		return b, fmt.Errorf("a batch holds at most %d events", MaxEvents)
	}
	return b, nil
}

func validText(s string) bool { return len(s) > 0 && len(s) <= maxText }

// Hasher replaces player IDs with a keyed hash, so that IDs never reach disk.
type Hasher struct{ key []byte }

func NewHasher(key string) Hasher { return Hasher{key: []byte(key)} }

// Player returns 64 bits of HMAC-SHA256. With 5 million players the chance that
// any two collide is below one in a million.
func (h Hasher) Player(id string) uint64 {
	m := hmac.New(sha256.New, h.key)
	m.Write([]byte(id))
	return binary.BigEndian.Uint64(m.Sum(nil))
}

// Fingerprint identifies the key without revealing it. Snapshots store it,
// because changing the key would turn every returning player into a stranger.
func (h Hasher) Fingerprint() uint64 { return h.Player("\x00fingerprint") }

// Accept drops events that are malformed or outside the time window and hashes
// the rest into a Record.
func (b Batch) Accept(now time.Time, h Hasher) (Record, []Rejection) {
	rec := Record{Kind: KindBatch, Received: now.UnixMilli(), Source: b.Source, Seq: b.Seq, Version: b.Version}
	rec.Events = make([]Event, 0, len(b.Events))
	oldest := now.Add(-MaxLateness).UnixMilli()
	newest := now.Add(MaxSkew).UnixMilli()
	var rejected []Rejection
	for i, e := range b.Events {
		reason := ""
		switch {
		case !validText(e.Name):
			reason = "bad name"
		case !validText(e.Player):
			reason = "bad player"
		case e.TS < oldest:
			reason = "too old"
		case e.TS > newest:
			reason = "in the future"
		}
		if reason != "" {
			rejected = append(rejected, Rejection{Index: i, Reason: reason})
			continue
		}
		rec.Events = append(rec.Events, Event{
			Name: e.Name, Player: h.Player(e.Player), TS: e.TS, New: e.New, Platform: ParsePlatform(e.Platform),
		})
	}
	return rec, rejected
}

// Day is the number of whole UTC days since 1970.
func Day(ms int64) int32 {
	const perDay = 24 * 60 * 60 * 1000
	d := ms / perDay
	if ms%perDay < 0 {
		d--
	}
	return int32(d)
}

// DayTime returns midnight UTC at the start of a day.
func DayTime(day int32) time.Time { return time.Unix(int64(day)*86400, 0).UTC() }
