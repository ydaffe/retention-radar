// Command radar collects events from Roblox games and finds drops in retention.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ydaffe/retention-radar/internal/event"
	"github.com/ydaffe/retention-radar/internal/server"
)

const usage = `usage: radar <command> [flags]

  demo    open a dashboard with made-up data
  serve   run the service (needs INGEST_KEY, READ_KEY and PLAYER_KEY)
  load    measure how much a running service can take
  eval    measure the drop detector on simulated games
`

func main() {
	if err := run(os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "radar:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return errors.New("no command given")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch args[0] {
	case "demo":
		return runDemo(ctx, args[1:])
	case "serve":
		return runServe(ctx, args[1:])
	case "load":
		return runLoad(ctx, args[1:])
	case "eval":
		return runEval(args[1:], os.Stdout)
	}
	fmt.Fprint(os.Stderr, usage)
	return fmt.Errorf("unknown command %q", args[0])
}

func runServe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8080", "address to listen on")
	dir := fs.String("data", "data", "folder for the log and snapshot")
	opt := server.DefaultOptions
	fs.DurationVar(&opt.SnapshotEvery, "snapshot", opt.SnapshotEvery, "time between snapshots")
	fs.Int64Var(&opt.SegmentBytes, "segment", opt.SegmentBytes, "size of one log file in bytes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if opt.SnapshotEvery <= 0 || opt.SegmentBytes <= 0 {
		return errors.New("-snapshot and -segment must be positive")
	}
	keys := map[string]string{}
	for _, name := range []string{"INGEST_KEY", "READ_KEY", "PLAYER_KEY"} {
		if keys[name] = os.Getenv(name); len(keys[name]) < 16 {
			return fmt.Errorf("set %s to a random text of at least 16 characters", name)
		}
	}
	hasher := event.NewHasher(keys["PLAYER_KEY"])
	engine, err := server.OpenEngine(*dir, hasher.Fingerprint(), opt)
	if err != nil {
		return err
	}
	defer engine.Close()
	api := &server.API{Engine: engine, Hasher: hasher, IngestKey: keys["INGEST_KEY"], ReadKey: keys["READ_KEY"], Now: time.Now}
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	slog.Info("listening", "url", "http://"+l.Addr().String())
	return serveHTTP(ctx, l, api.Handler())
}

// serveHTTP returns after ctx ends and open requests have been answered.
func serveHTTP(ctx context.Context, l net.Listener, h http.Handler) error {
	srv := &http.Server{
		Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(l) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		grace, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(grace)
	}
}
