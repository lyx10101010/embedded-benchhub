package proc

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A tool installed after benchhub started is on the saved PATH only.
func TestLookPathSearchesTheSavedPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs an executable without an extension")
	}
	dir := t.TempDir()
	tool := filepath.Join(dir, "newtool-for-test")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := savedPath
	t.Cleanup(func() { savedPath = old })
	savedPath = func() []string { return nil }
	if _, err := LookPath("newtool-for-test"); err == nil {
		t.Fatal("found without the saved PATH")
	}
	savedPath = func() []string { return []string{"", dir} }
	got, err := LookPath("newtool-for-test")
	if err != nil || got != tool {
		t.Fatalf("got %q, %v", got, err)
	}
	// A path is looked at as given, never in the saved PATH.
	if _, err := LookPath("./newtool-for-test"); err == nil {
		t.Fatal("a relative path was searched for")
	}
}
