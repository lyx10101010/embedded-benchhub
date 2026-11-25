package jlink

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersionOrder(t *testing.T) {
	order := []string{"JLink_V1012", "JLink_V858", "JLink_V8.18", "JLink_V794e", "JLink_V794", "JLink_V698a", "JLink"}
	for i := 1; i < len(order); i++ {
		if version(order[i-1]) <= version(order[i]) {
			t.Errorf("%s should sort before %s", order[i-1], order[i])
		}
	}
	if version("JLink_V8.58") != version("JLink_V858") {
		t.Error("V8.58 and V858 differ")
	}
}

// fakeInstall makes root/name holding empty files named like the SEGGER
// programs; FindTools only checks that they exist.
func fakeInstall(t *testing.T, root, name string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gdb, cmd := toolNames()
	for _, n := range []string{gdb, cmd} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestFindToolsPicksTheNewestInstall(t *testing.T) {
	root := t.TempDir()
	fakeInstall(t, root, "JLink_V794e")
	newest := fakeInstall(t, root, "JLink_V858")
	fakeInstall(t, root, "JLink_V818")
	if err := os.MkdirAll(filepath.Join(root, "JLink_V900"), 0o755); err != nil { // an uninstalled leftover
		t.Fatal(err)
	}

	// The folder set for a device may be the SEGGER folder itself.
	got, err := FindTools(root)
	if err != nil || got.Dir() != newest {
		t.Fatalf("FindTools(%s) = %+v, %v; want %s", root, got, err, newest)
	}
	// Or one install, even an older one.
	older := filepath.Join(root, "JLink_V794e")
	if got, err := FindTools(older); err != nil || got.Dir() != older {
		t.Fatalf("FindTools(%s) = %+v, %v", older, got, err)
	}
	if got := candidates([]string{root}, []string{filepath.Join(root, "JLink_V818")}); len(got) != 4 || got[0] != filepath.Join(root, "JLink_V900") {
		t.Fatalf("candidates: %v", got)
	}

	empty := t.TempDir()
	_, err = FindTools(empty)
	if !errors.Is(err, ErrNoTools) || !strings.Contains(err.Error(), empty) {
		t.Fatalf("FindTools on an empty folder: %v", err)
	}
}
