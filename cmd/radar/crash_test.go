package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ydaffe/retention-radar/internal/event"
)

// The test binary runs the real program when this is set.
func TestMain(m *testing.M) {
	if os.Getenv("RADAR_CHILD") == "1" {
		if err := run(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// The server is killed without warning, again and again, while 20 clients send
// and retry. At the end every event must have been counted exactly once.
func TestKilledServerCountsEverythingOnce(t *testing.T) {
	kills := 15
	if testing.Short() {
		kills = 3
	}
	const key = "test-key-test-key"
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	dir := t.TempDir()
	start := func() *exec.Cmd {
		cmd := exec.Command(os.Args[0], "serve", "-addr", addr, "-data", dir,
			"-snapshot", "3ms", "-segment", "20000") // so that kills land inside snapshots and log clean-up too
		cmd.Env = append(os.Environ(), "RADAR_CHILD=1", "INGEST_KEY="+key, "READ_KEY="+key, "PLAYER_KEY="+key)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	c := client{url: "http://" + addr, key: key, http: &http.Client{Timeout: 5 * time.Second}}
	var sending atomic.Bool
	sending.Store(true)
	var batches, retries atomic.Int64
	var wg sync.WaitGroup
	for s := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b := event.Batch{Source: "server-" + strconv.Itoa(s), Version: "1"}
			for sending.Load() {
				b.Seq++
				b.Events = b.Events[:0]
				for range 10 {
					b.Events = append(b.Events, event.Incoming{Name: "x", Player: strconv.Itoa(rand.IntN(500)), TS: time.Now().UnixMilli()})
				}
				n, err := c.send(ctx, b)
				if err != nil {
					t.Error(err)
					return
				}
				batches.Add(1)
				retries.Add(int64(n))
			}
		}()
	}

	cmd := start()
	for range kills {
		time.Sleep(time.Duration(100+rand.IntN(300)) * time.Millisecond)
		cmd.Process.Kill()
		cmd.Wait()
		cmd = start()
	}
	sending.Store(false)
	wg.Wait()

	want := batches.Load()
	var got struct {
		Events, Batches  int64
		DuplicateBatches int64 `json:"duplicate_batches"`
		MissingBatches   int64 `json:"missing_batches"`
		LagBytes         int64 `json:"lag_bytes"`
	}
	for ctx.Err() == nil {
		req, _ := http.NewRequestWithContext(ctx, "GET", c.url+"/v1/stats", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		res, err := c.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		err = json.NewDecoder(res.Body).Decode(&got)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got.LagBytes == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cmd.Process.Kill()
	cmd.Wait()
	if _, err := os.Stat(filepath.Join(dir, "log", fmt.Sprintf("%020d.log", 0))); !os.IsNotExist(err) {
		t.Error("the first log file is still there, so snapshots and clean-up were never tested")
	}
	t.Logf("%d kills, %d batches, %d retries, %d duplicates dropped", kills, want, retries.Load(), got.DuplicateBatches)
	if got.Batches != want || got.Events != want*10 || got.MissingBatches != 0 {
		t.Errorf("counted %d batches and %d events with %d missing, want %d and %d with none",
			got.Batches, got.Events, got.MissingBatches, want, want*10)
	}
}
