package main

import (
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"time"

	"github.com/ydaffe/retention-radar/internal/event"
	"github.com/ydaffe/retention-radar/internal/server"
	"github.com/ydaffe/retention-radar/internal/sim"
)

// runDemo sends 64 simulated days through the real log and state, then serves
// the dashboard. Only the clock and the HTTP step on the way in are replaced.
func runDemo(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8080", "address to listen on; the demo has no password")
	if err := fs.Parse(args); err != nil {
		return err
	}
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	defer l.Close()
	dir, err := os.MkdirTemp("", "radar-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	hasher := event.NewHasher("demo")
	engine, err := server.OpenEngine(dir, hasher.Fingerprint(), server.DefaultOptions)
	if err != nil {
		return err
	}
	defer engine.Close()

	end := time.Now().UTC().Truncate(24 * time.Hour).Add(2 * time.Hour)
	first := event.Day(end.UnixMilli()) - int32(sim.Demo.Days)
	fmt.Println("Making up", sim.Demo.Days, "days of data...")
	err = sim.Demo.Run(rand.New(rand.NewPCG(1, 1)), first, func(day int, b event.Batch) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rec, _ := b.Accept(event.DayTime(first+int32(day)+1), hasher)
		return engine.Add(rec)
	})
	if err != nil {
		return err
	}
	for engine.Lag() > 0 && engine.Err() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	api := &server.API{Engine: engine, Hasher: hasher, Now: func() time.Time { return end }}
	fmt.Printf("Open http://%s (Ctrl+C to stop). All of this data is made up.\n", l.Addr())
	return serveHTTP(ctx, l, api.Handler())
}
