package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/ydaffe/retention-radar/internal/event"
)

// runLoad sends batches at a fixed rate, whether or not the service keeps up.
// Latency counts from when a batch was due, not from when it was sent: a slow
// moment then shows up in every batch that had to wait behind it.
func runLoad(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	url := fs.String("url", "http://127.0.0.1:8080", "service to test")
	rate := fs.Int("rate", 500, "batches a second")
	size := fs.Int("events", 100, "events in a batch")
	servers := fs.Int("servers", 200, "simulated game servers; each sends one batch at a time")
	duration := fs.Duration("time", 20*time.Second, "how long to send")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *rate < 1 || *servers < 1 || *size < 1 || *size > event.MaxEvents {
		return errors.New("rate and servers must be positive, and events from 1 to 500")
	}
	c := client{url: *url, key: os.Getenv("INGEST_KEY"), http: &http.Client{
		Timeout: 10 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: *servers},
	}}
	run := strconv.FormatInt(time.Now().UnixNano(), 36)

	total := int(duration.Seconds() * float64(*rate))
	due := make(chan time.Time, total)
	var (
		mu        sync.Mutex
		latencies []time.Duration
		retries   int
		failure   error
		wg        sync.WaitGroup
	)
	for s := range *servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b := event.Batch{Source: fmt.Sprintf("load-%s-%d", run, s), Version: "1", Events: make([]event.Incoming, *size)}
			for t := range due {
				b.Seq++
				for i := range b.Events {
					b.Events[i] = event.Incoming{Name: "session_start", Player: strconv.Itoa(rand.IntN(1_000_000)),
						TS: time.Now().UnixMilli(), New: rand.IntN(4) == 0, Platform: "mobile"}
				}
				n, err := c.send(ctx, b)
				mu.Lock()
				retries += n
				if err != nil {
					failure = err
				} else {
					latencies = append(latencies, time.Since(t))
				}
				mu.Unlock()
			}
		}()
	}
	start := time.Now()
	for i := range total {
		t := start.Add(time.Duration(i) * time.Second / time.Duration(*rate))
		time.Sleep(time.Until(t))
		if ctx.Err() != nil {
			break
		}
		due <- t
	}
	close(due)
	wg.Wait()
	took := time.Since(start)
	if len(latencies) == 0 {
		return fmt.Errorf("nothing was accepted: %w", failure)
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	at := func(q float64) time.Duration {
		return latencies[int(q*float64(len(latencies)-1))].Round(10 * time.Microsecond)
	}
	fmt.Printf("%d of %d batches accepted, %d retries, %.0f events/s\n", len(latencies), total, retries,
		float64(len(latencies)**size)/took.Seconds())
	fmt.Printf("latency p50 %v, p99 %v, max %v\n", at(0.5), at(0.99), at(1))
	return failure
}

type client struct {
	url, key string
	http     *http.Client
}

// send repeats a batch, with the same number, until it is accepted, refused for
// good, or ctx ends. This is the same rule that the Roblox client follows.
func (c client) send(ctx context.Context, b event.Batch) (retries int, err error) {
	body, err := json.Marshal(b)
	if err != nil {
		return 0, err
	}
	for wait := 20 * time.Millisecond; ; wait = min(2*wait, 2*time.Second) {
		code, err := c.post(ctx, body)
		switch {
		case err == nil && code == http.StatusOK:
			return retries, nil
		case err == nil && code < 500 && code != http.StatusTooManyRequests && code != http.StatusRequestTimeout:
			return retries, fmt.Errorf("the service answered %d", code)
		}
		retries++
		select {
		case <-ctx.Done():
			return retries, ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (c client) post(ctx context.Context, body []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"/v1/batches", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	_, err = io.Copy(io.Discard, res.Body)
	return res.StatusCode, err
}
