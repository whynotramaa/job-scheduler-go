package chaos

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Runs the L2 smoke seeds plus every fixed regression schedule. Needs Docker; opt in with JOBSCHED_CHAOS=1.
func TestChaos_SmokeAndRegressionSchedules(t *testing.T) {
	if os.Getenv("JOBSCHED_CHAOS") != "1" {
		t.Skip("set JOBSCHED_CHAOS=1 to run the chaos suite")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	bin, out := t.TempDir(), t.TempDir()
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin+"/", "./cmd/schedulerd", "./cmd/worker", "./cmd/chaos") // #nosec G204 -- fixed build
	build.Dir = root
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, b)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), filepath.Join(bin, "chaos"), append(args, "--bin", bin, "--out", out)...) // #nosec G204 G702 -- harness binary
		cmd.Env = append(os.Environ(), "JOBSCHED_ALLOW_CHAOS=1")
		b, err := cmd.CombinedOutput()
		t.Logf("%s", b)
		if err != nil {
			t.Fatalf("chaos %v: %v", args, err)
		}
	}
	seeds := os.Getenv("JOBSCHED_CHAOS_SEEDS")
	if seeds == "" {
		seeds = "1 2 3 4 5"
	}
	run("smoke", "--seeds", seeds, "--duration", "15s")
	files, _ := filepath.Glob(filepath.Join(root, "test/chaos/schedules/*.json"))
	for _, f := range files {
		run("run", "--schedule", f)
	}
}
