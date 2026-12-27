package server

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/ydaffe/retention-radar/internal/state"
)

// Runs the Roblox client and feeds what it sends to the real API, so the two
// halves cannot drift apart. CI installs luau; elsewhere the test is optional.
func TestAcceptsWhatTheRobloxClientSends(t *testing.T) {
	luau, err := exec.LookPath("luau")
	if err != nil {
		t.Skip("luau is not installed")
	}
	out, err := exec.Command(luau, "../../roblox/tests/contract.luau", "-a", fmt.Sprint(now.UnixMilli())).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	a := newAPI(t, t.TempDir())
	defer a.Engine.Close()
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, line := range lines {
		if code, b := call(a, "POST", "/v1/batches", "in", line); code != 200 || strings.Contains(b, "rejected") {
			t.Fatalf("%d %s for %.200s", code, b, line)
		}
	}
	wait(t, a.Engine)
	a.Engine.View(func(s *state.State) {
		want := state.Counters{Events: 701, Batches: 2, DuplicateBatches: 4}
		if len(lines) != 6 || s.Counters != want {
			t.Errorf("%d requests gave %+v, want 6 and %+v", len(lines), s.Counters, want)
		}
		if c := s.Cohorts()["mobile"]; len(c) != 1 || c[0].Size != 350 {
			t.Errorf("new mobile players = %+v, want 350", c)
		}
	})
}
