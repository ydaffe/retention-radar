package server

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ydaffe/retention-radar/internal/event"
	"github.com/ydaffe/retention-radar/internal/sim"
	"github.com/ydaffe/retention-radar/internal/state"
)

var now = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

func newAPI(t *testing.T, dir string) *API {
	t.Helper()
	h := event.NewHasher("player")
	e, err := OpenEngine(dir, h.Fingerprint(), DefaultOptions)
	if err != nil {
		t.Fatal(err)
	}
	return &API{Engine: e, Hasher: h, IngestKey: "in", ReadKey: "out", Now: func() time.Time { return now }}
}

func call(a *API, method, path, key, body string) (int, string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	b, _ := io.ReadAll(w.Body)
	return w.Code, string(b)
}

func body(seq int, player string) string {
	return fmt.Sprintf(`{"source":"s","seq":%d,"version":"1","events":[{"name":"session_start","player":%q,"ts":%d,"new":true}]}`,
		seq, player, now.UnixMilli())
}

func wait(t *testing.T, e *Engine) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); e.Lag() > 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the state never caught up")
		}
	}
}

func TestStatusCodes(t *testing.T) {
	a := newAPI(t, t.TempDir())
	defer a.Engine.Close()
	old := strings.Replace(body(1, "1"), fmt.Sprint(now.UnixMilli()), "5", 1)
	tests := []struct {
		name, method, path, key, body string
		want                          int
	}{
		{"good", "POST", "/v1/batches", "in", body(1, "1"), 200},
		{"no key", "POST", "/v1/batches", "", body(1, "1"), 401},
		{"read key cannot write", "POST", "/v1/batches", "out", body(1, "1"), 401},
		{"ingest key cannot read", "GET", "/v1/report", "in", "", 401},
		{"read", "GET", "/v1/report", "out", "", 200},
		{"stats", "GET", "/v1/stats", "out", "", 200},
		{"bad json", "POST", "/v1/batches", "in", "{", 400},
		{"too large", "POST", "/v1/batches", "in", `{"source":"` + strings.Repeat("a", event.MaxBody) + `"}`, 413},
		{"only old events", "POST", "/v1/batches", "in", old, 200},
		{"erase without key", "DELETE", "/v1/players/1", "", "", 401},
		{"erase", "DELETE", "/v1/players/1", "in", "", 204},
		{"health", "GET", "/healthz", "", "", 200},
		{"dashboard", "GET", "/", "", "", 200},
		{"unknown", "GET", "/nope", "", "", 404},
	}
	for _, tt := range tests {
		if code, b := call(a, tt.method, tt.path, tt.key, tt.body); code != tt.want {
			t.Errorf("%s: %d %s, want %d", tt.name, code, b, tt.want)
		}
	}
}

func TestRestartContinuesWithoutCountingTwice(t *testing.T) {
	dir := t.TempDir()
	a := newAPI(t, dir)
	call(a, "POST", "/v1/batches", "in", body(1, "1"))
	call(a, "POST", "/v1/batches", "in", body(2, "2"))
	a.Engine.Close()

	a = newAPI(t, dir)
	defer a.Engine.Close()
	call(a, "POST", "/v1/batches", "in", body(2, "2")) // a retry of a batch from before the restart
	call(a, "POST", "/v1/batches", "in", body(3, "3"))
	wait(t, a.Engine)
	a.Engine.View(func(s *state.State) {
		want := state.Counters{Events: 3, Batches: 3, DuplicateBatches: 1}
		if s.Counters != want || s.Players() != 3 {
			t.Errorf("counters = %+v with %d players, want %+v with 3", s.Counters, s.Players(), want)
		}
	})
}

func TestRefusesToStartWithTheWrongKey(t *testing.T) {
	dir := t.TempDir()
	a := newAPI(t, dir)
	call(a, "POST", "/v1/batches", "in", body(1, "1"))
	a.Engine.Close()
	if _, err := OpenEngine(dir, 123, DefaultOptions); err == nil {
		t.Error("started with a different player key")
	}
}

func TestPlayerIDsNeverReachDisk(t *testing.T) {
	dir := t.TempDir()
	a := newAPI(t, dir)
	const id = "9876543210123"
	call(a, "POST", "/v1/batches", "in", body(1, id))
	call(a, "DELETE", "/v1/players/"+id, "in", "")
	a.Engine.Close()
	files := 0
	filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), id) {
			t.Errorf("%s contains a player ID", path)
		}
		return err
	})
	if files < 2 {
		t.Errorf("looked at %d files, expected a log and a snapshot", files)
	}
}

// The whole path: a bad update hurts mobile players, and the report must say
// so, name the version, and leave the other platforms alone.
func TestReportFindsTheBadUpdate(t *testing.T) {
	a := newAPI(t, t.TempDir())
	defer a.Engine.Close()
	g := sim.Demo
	first := event.Day(now.UnixMilli()) - int32(g.Days)
	err := g.Run(rand.New(rand.NewPCG(1, 1)), first, func(day int, b event.Batch) error {
		rec, rejected := b.Accept(event.DayTime(first+int32(day)+1), a.Hasher)
		if len(rejected) > 0 {
			return fmt.Errorf("rejected %v", rejected[0])
		}
		return a.Engine.Add(rec)
	})
	if err != nil {
		t.Fatal(err)
	}
	wait(t, a.Engine)
	_, b := call(a, "GET", "/v1/report", "out", "")
	var rep Report
	if err := json.Unmarshal([]byte(b), &rep); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, al := range rep.Alerts {
		t.Log(al.Text)
		if al.Platform != "all" && al.Platform != "mobile" {
			t.Errorf("false alarm: %s", al.Text)
		}
		if al.Platform == "mobile" && al.Window == 1 && al.First == date(first+int32(g.BadFrom)) {
			found = strings.Contains(al.Text, "418")
		}
	}
	if !found {
		t.Error("the bad update was not found on its first day")
	}
}
