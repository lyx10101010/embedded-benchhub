//go:build windows

package proc

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// parent starts a long-running tool with Start, prints its process ID and
// ends at once without stopping it, as a benchhub that is killed would.
func parent() int {
	tool := helper("PROC_TEST_SLEEP=60")
	if err := Start(tool); err != nil {
		fmt.Println("start:", err)
		return 1
	}
	fmt.Println(tool.Process.Pid)
	return 0
}

// A tool must not outlive benchhub: a J-Link GDB Server left running held
// the probe, and the next benchhub could not reach the target.
func TestAToolEndsWithBenchhub(t *testing.T) {
	cmd := helper("PROC_TEST_PARENT=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(out).ReadString('\n')
	_ = cmd.Wait()
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("the parent printed %q", line)
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return // already gone
	}
	defer windows.CloseHandle(h)
	ev, _ := windows.WaitForSingleObject(h, uint32((5 * time.Second).Milliseconds()))
	if ev != windows.WAIT_OBJECT_0 {
		_ = windows.TerminateProcess(h, 1)
		t.Fatal("the tool kept running after the program that started it ended")
	}
}
