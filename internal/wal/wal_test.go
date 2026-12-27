package wal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func open(t *testing.T, dir string, seg int64) *Log {
	t.Helper()
	l, err := Open(dir, seg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

func readAll(t *testing.T, l *Log, off int64) []string {
	t.Helper()
	var out []string
	for {
		ps, next, err := l.Read(off, 64)
		if err != nil {
			t.Fatal(err)
		}
		if len(ps) == 0 {
			return out
		}
		for _, p := range ps {
			out = append(out, string(p))
		}
		off = next
	}
}

func appendN(t *testing.T, l *Log, from, to int) {
	t.Helper()
	for i := from; i < to; i++ {
		if err := l.Append(fmt.Appendf(nil, "record-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReopenKeepsOrderAcrossSegments(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, 50)
	appendN(t, l, 0, 20)
	l.Close()
	l = open(t, dir, 50)
	appendN(t, l, 20, 30)
	got := readAll(t, l, 0)
	if len(got) != 30 || len(l.starts) < 5 {
		t.Fatalf("%d records in %d segments", len(got), len(l.starts))
	}
	for i, g := range got {
		if g != fmt.Sprintf("record-%d", i) {
			t.Fatalf("record %d = %q", i, g)
		}
	}
}

func TestConcurrentAppendsShareSyncs(t *testing.T) {
	l := open(t, t.TempDir(), 1<<20)
	syncs := 0
	l.sync = func(f *os.File) error { syncs++; return f.Sync() }
	const writers, each = 32, 50
	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				if err := l.Append(fmt.Appendf(nil, "%d/%d", w, i)); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	l.Close()
	seen := map[string]bool{}
	for _, r := range readAll(t, l, 0) {
		seen[r] = true
	}
	if len(seen) != writers*each {
		t.Errorf("read back %d records, want %d", len(seen), writers*each)
	}
	if syncs >= writers*each {
		t.Errorf("%d syncs for %d records: nothing was grouped", syncs, writers*each)
	}
}

// Every possible cut through the last record must keep all earlier records.
func TestRecoversFromEveryTornTail(t *testing.T) {
	src := t.TempDir()
	l := open(t, src, 1<<20)
	appendN(t, l, 0, 3)
	keep, _ := l.End()
	appendN(t, l, 3, 4)
	l.Close()
	name := filepath.Base(l.path(0))
	data, err := os.ReadFile(filepath.Join(src, name))
	if err != nil {
		t.Fatal(err)
	}
	for cut := int(keep); cut < len(data); cut++ {
		for _, tail := range []string{"", "\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00", "garbage-garbage"} {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, name), append(data[:cut:cut], tail...), 0o644); err != nil {
				t.Fatal(err)
			}
			l := open(t, dir, 1<<20)
			if got := readAll(t, l, 0); len(got) != 3 {
				t.Fatalf("cut at %d with tail %q: %d records, want 3", cut, tail, len(got))
			}
			appendN(t, l, 3, 4) // the log must still accept writes
			if got := readAll(t, l, 0); len(got) != 4 {
				t.Fatalf("append after recovery: %d records", len(got))
			}
		}
	}
}

func TestDamageInAnOldSegmentIsAnError(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, 50)
	appendN(t, l, 0, 20)
	l.Close()
	data, _ := os.ReadFile(l.path(0))
	data[len(data)-1] ^= 1
	if err := os.WriteFile(l.path(0), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, 50); err == nil {
		t.Fatal("opened a log with damaged acknowledged data")
	}
}

func TestStopsForGoodAfterASyncError(t *testing.T) {
	l := open(t, t.TempDir(), 1<<20)
	appendN(t, l, 0, 1)
	l.sync = func(*os.File) error { return errors.New("disk on fire") }
	if err := l.Append([]byte("x")); err == nil {
		t.Fatal("acknowledged a record that was not synced")
	}
	l.sync = (*os.File).Sync
	if err := l.Append([]byte("y")); err == nil {
		t.Fatal("kept going after a sync error")
	}
	if got := readAll(t, l, 0); len(got) != 1 {
		t.Fatalf("readers see %d records, want only the durable one", len(got))
	}
}

func TestFullQueueReportsBusy(t *testing.T) {
	l := open(t, t.TempDir(), 1<<20)
	block, entered := make(chan struct{}), make(chan struct{}, 1)
	l.sync = func(f *os.File) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-block
		return nil
	}
	var wg sync.WaitGroup
	send := func() {
		wg.Add(1)
		go func() { defer wg.Done(); l.Append([]byte("x")) }()
	}
	send()
	<-entered // the writer is now stuck in sync, so nothing drains the queue
	for range queueSize {
		l.queue <- request{frame: []byte("x"), done: make(chan error, 1)}
	}
	if err := l.Append([]byte("x")); !errors.Is(err, ErrBusy) {
		t.Errorf("err = %v, want ErrBusy", err)
	}
	close(block)
	wg.Wait()
}

func TestTrimKeepsWhatIsStillNeeded(t *testing.T) {
	l := open(t, t.TempDir(), 50)
	appendN(t, l, 0, 20)
	off := l.starts[3]
	want := len(readAll(t, l, off))
	if err := l.Trim(off); err != nil {
		t.Fatal(err)
	}
	if l.starts[0] != off || len(readAll(t, l, off)) != want {
		t.Error("trim removed the wrong segments")
	}
	if _, _, err := l.Read(0, 64); err == nil {
		t.Error("reading trimmed data should fail")
	}
}
