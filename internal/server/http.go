package server

import (
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ydaffe/retention-radar/internal/event"
	"github.com/ydaffe/retention-radar/internal/state"
	"github.com/ydaffe/retention-radar/internal/wal"
)

//go:embed dashboard.html
var dashboard []byte

const reportTTL = 5 * time.Second

// API serves HTTP. An empty ReadKey leaves the reports open.
type API struct {
	Engine    *Engine
	Hasher    event.Hasher
	IngestKey string
	ReadKey   string
	Now       func() time.Time

	mu       sync.Mutex // also makes concurrent readers share one computation
	report   Report
	reportAt time.Time
}

// Handler returns the routes.
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/batches", a.ingest)
	mux.HandleFunc("DELETE /v1/players/{id}", a.erase)
	mux.HandleFunc("GET /v1/report", a.read(func() any { return a.cachedReport() }))
	mux.HandleFunc("GET /v1/stats", a.read(a.stats))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if a.Engine.Err() != nil { // details go to the server's own log only
			fail(w, http.StatusServiceUnavailable, "the server needs a restart")
			return
		}
		reply(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy",
			"default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		w.Write(dashboard)
	})
	return mux
}

func allowed(r *http.Request, key string) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	// Comparing hashes takes the same time however much of the key is right.
	x, y := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(key))
	return ok && key != "" && subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

func (a *API) ingest(w http.ResponseWriter, r *http.Request) {
	if !allowed(r, a.IngestKey) {
		fail(w, http.StatusUnauthorized, "missing or wrong key")
		return
	}
	batch, err := event.Decode(http.MaxBytesReader(w, r.Body, event.MaxBody))
	if err != nil {
		code := http.StatusBadRequest
		if tooBig := new(http.MaxBytesError); errors.As(err, &tooBig) {
			code = http.StatusRequestEntityTooLarge
		}
		fail(w, code, err.Error())
		return
	}
	rec, rejected := batch.Accept(a.Now(), a.Hasher)
	if len(rec.Events) > 0 && !a.add(w, rec) {
		return
	}
	reply(w, http.StatusOK, struct {
		Accepted int               `json:"accepted"`
		Rejected []event.Rejection `json:"rejected,omitempty"`
	}{len(rec.Events), rejected})
}

// erase handles data deletion requests. The ID is hashed like any other, so the
// log never holds it either.
func (a *API) erase(w http.ResponseWriter, r *http.Request) {
	if !allowed(r, a.IngestKey) {
		fail(w, http.StatusUnauthorized, "missing or wrong key")
		return
	}
	rec := event.Record{Kind: event.KindErase, Received: a.Now().UnixMilli(), Player: a.Hasher.Player(r.PathValue("id"))}
	if a.add(w, rec) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (a *API) add(w http.ResponseWriter, rec event.Record) bool {
	err := a.Engine.Add(rec)
	switch {
	case err == nil:
		return true
	case errors.Is(err, wal.ErrBusy):
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusServiceUnavailable, "busy, try again")
	default:
		slog.Error("could not store a batch", "err", err)
		fail(w, http.StatusServiceUnavailable, "not stored, try again")
	}
	return false
}

func (a *API) read(get func() any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.ReadKey != "" && !allowed(r, a.ReadKey) {
			fail(w, http.StatusUnauthorized, "missing or wrong key")
			return
		}
		reply(w, http.StatusOK, get())
	}
}

func (a *API) cachedReport() Report {
	a.mu.Lock()
	defer a.mu.Unlock()
	if now := a.Now(); a.reportAt.IsZero() || now.Sub(a.reportAt).Abs() >= reportTTL {
		a.Engine.View(func(s *state.State) { a.report = Build(s, now) })
		a.reportAt = now
	}
	return a.report
}

func (a *API) stats() any {
	out := struct {
		state.Counters
		Players  int   `json:"players"`
		Servers  int   `json:"servers"`
		LagBytes int64 `json:"lag_bytes"`
	}{LagBytes: a.Engine.Lag()}
	a.Engine.View(func(s *state.State) {
		out.Counters, out.Players, out.Servers = s.Counters, s.Players(), s.Sources()
	})
	return out
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	reply(w, code, map[string]string{"error": msg})
}
