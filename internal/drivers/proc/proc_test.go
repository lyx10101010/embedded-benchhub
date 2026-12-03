package proc

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"
)

// The test binary plays the child processes: PROC_TEST_EXIT makes it exit
// with that status, PROC_TEST_SLEEP makes it wait that many seconds.
func TestMain(m *testing.M) {
	if s := os.Getenv("PROC_TEST_EXIT"); s != "" {
		n, _ := strconv.Atoi(s)
		os.Exit(n)
	}
	if s := os.Getenv("PROC_TEST_SLEEP"); s != "" {
		n, _ := strconv.Atoi(s)
		time.Sleep(time.Duration(n) * time.Second)
		os.Exit(0)
	}
	if os.Getenv("PROC_TEST_PARENT") != "" {
		os.Exit(parent())
	}
	os.Exit(m.Run())
}

// helper is a command that runs this test binary as a child.
func helper(env ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), env...)
	HideWindow(cmd)
	return cmd
}

func TestRunWaitsForTheTool(t *testing.T) {
	err := Run(helper("PROC_TEST_EXIT=3"))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("Run = %v, want exit status 3", err)
	}
	if err := Run(helper("PROC_TEST_EXIT=0")); err != nil {
		t.Fatal(err)
	}
}

// Since gives what was written after a mark, so an operation can quote the
// program's own messages about it; what the tail no longer keeps is gone.
func TestTailSince(t *testing.T) {
	tail := &Tail{Max: 16}
	_, _ = tail.Write([]byte("old line\n"))
	m := tail.Mark()
	if got := tail.Since(m); got != "" {
		t.Fatalf("nothing written yet: %q", got)
	}
	_, _ = tail.Write([]byte("Error: x\n"))
	if got := tail.Since(m); got != "Error: x\n" {
		t.Fatalf("Since = %q", got)
	}
	_, _ = tail.Write([]byte("0123456789abcdef"))
	if got := tail.Since(m); got != "0123456789abcdef" {
		t.Fatalf("more than the tail keeps: %q", got)
	}
}
