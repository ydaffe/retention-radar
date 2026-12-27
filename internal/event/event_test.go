package event

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

func TestDecodeRejectsBadBatches(t *testing.T) {
	tests := map[string]string{
		"not json":      `{`,
		"trailing data": `{"source":"a","seq":1,"events":[{"name":"x","player":"1","ts":1}]} {}`,
		"no source":     `{"seq":1,"events":[{}]}`,
		"seq zero":      `{"source":"a","seq":0,"events":[{}]}`,
		"negative seq":  `{"source":"a","seq":-1,"events":[{}]}`,
		"no events":     `{"source":"a","seq":1,"events":[]}`,
		"long source":   `{"source":"` + strings.Repeat("a", 65) + `","seq":1,"events":[{}]}`,
		"too many":      `{"source":"a","seq":1,"events":[{}` + strings.Repeat(",{}", MaxEvents) + `]}`,
	}
	for name, body := range tests {
		if _, err := Decode(strings.NewReader(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAcceptKeepsGoodEventsAndExplainsTheRest(t *testing.T) {
	ms := now.UnixMilli()
	b := Batch{Source: "s", Seq: 1, Events: []Incoming{
		{Name: "a", Player: "1", TS: ms},
		{Name: "", Player: "1", TS: ms},
		{Name: "a", Player: "", TS: ms},
		{Name: "a", Player: "1", TS: ms - MaxLateness.Milliseconds() - 1},
		{Name: "a", Player: "1", TS: ms - MaxLateness.Milliseconds()},
		{Name: "a", Player: "1", TS: ms + MaxSkew.Milliseconds() + 1},
		{Name: "a", Player: "1", TS: ms, Platform: "toaster"},
	}}
	rec, rej := b.Accept(now, NewHasher("k"))
	if len(rec.Events) != 3 {
		t.Fatalf("accepted %d events, want 3", len(rec.Events))
	}
	want := []Rejection{{1, "bad name"}, {2, "bad player"}, {3, "too old"}, {5, "in the future"}}
	if !reflect.DeepEqual(rej, want) {
		t.Errorf("rejections = %v, want %v", rej, want)
	}
	if rec.Events[2].Platform != Other {
		t.Errorf("unknown platform = %v, want other", rec.Events[2].Platform)
	}
}

func TestHashDependsOnKey(t *testing.T) {
	a, b := NewHasher("one"), NewHasher("two")
	if a.Player("7") != a.Player("7") {
		t.Error("hash is not stable")
	}
	if a.Player("7") == b.Player("7") || a.Fingerprint() == b.Fingerprint() {
		t.Error("hash does not depend on the key")
	}
}

func TestDay(t *testing.T) {
	for ms, want := range map[int64]int32{0: 0, 86399999: 0, 86400000: 1, -1: -1, -86400000: -1} {
		if got := Day(ms); got != want {
			t.Errorf("Day(%d) = %d, want %d", ms, got, want)
		}
	}
}

func sample() Record {
	return Record{Kind: KindBatch, Received: now.UnixMilli(), Source: "srv", Seq: 9, Version: "12", Events: []Event{
		{Name: "session_start", Player: 1 << 63, TS: now.UnixMilli() - 5, New: true, Platform: VR},
		{Name: "x", Player: 0, TS: now.UnixMilli() + 5},
	}}
}

func TestRecordRoundTrip(t *testing.T) {
	for _, r := range []Record{sample(), {Kind: KindErase, Received: 5, Player: 77}} {
		got, err := Unmarshal(r.Marshal())
		if err != nil || !reflect.DeepEqual(got, r) {
			t.Errorf("got %+v, %v\nwant %+v", got, err, r)
		}
	}
}

func FuzzUnmarshal(f *testing.F) {
	f.Add(sample().Marshal())
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := Unmarshal(b) // must never panic
		if err != nil {
			return
		}
		again, err := Unmarshal(r.Marshal())
		if err != nil || !reflect.DeepEqual(r, again) {
			t.Fatalf("does not survive a round trip: %+v", r)
		}
	})
}
