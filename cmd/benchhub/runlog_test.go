package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestRunLogAppendsAndKeepsOneOldCopy(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	f, err := openRunLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("first run\n")
	_ = f.Close()
	if f, err = openRunLog(dir); err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("second run\n")
	_ = f.Close()
	path := filepath.Join(dir, "benchhub.log")
	if b, _ := os.ReadFile(path); string(b) != "first run\nsecond run\n" {
		t.Fatalf("log %q", b)
	}

	if err := os.WriteFile(path, make([]byte, maxRunLog+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if f, err = openRunLog(dir); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if st, err := os.Stat(path + ".1"); err != nil || st.Size() != maxRunLog+1 {
		t.Fatalf("old log not kept: %v", err)
	}
	if st, _ := os.Stat(path); st.Size() != 0 {
		t.Fatalf("new log has %d bytes", st.Size())
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("no console") }

// Once the console window is gone, writes to it fail. The log file must
// still get every message.
func TestLogSurvivesALostConsole(t *testing.T) {
	var file bytes.Buffer
	w := io.MultiWriter(bestEffort{brokenWriter{}}, &file)
	if _, err := w.Write([]byte("stopping\n")); err != nil {
		t.Fatal(err)
	}
	if file.String() != "stopping\n" {
		t.Fatalf("log file got %q", file.String())
	}
}
