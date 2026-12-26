package uploads

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/folder"
)

func TestSaveGetAndValidate(t *testing.T) {
	s := New(t.TempDir())
	f, err := s.Save(`C:\build\zephyr app.hex`, strings.NewReader(":00000001FF\n"))
	if err != nil {
		t.Fatal(err)
	}
	if f.Name != "zephyr_app.hex" || len(f.ID) != 16 || f.Size != 12 {
		t.Fatalf("saved %+v", f)
	}
	got, err := s.Get(f.ID)
	if err != nil || got.Path != f.Path || got.Name != f.Name {
		t.Fatalf("get %+v %v", got, err)
	}
	if b, _ := os.ReadFile(got.Path); string(b) != ":00000001FF\n" {
		t.Fatalf("content %q", b)
	}
	again, _ := s.Save("other-name.hex", strings.NewReader(":00000001FF\n"))
	if again.ID != f.ID {
		t.Fatal("same content got a different id")
	}
	for _, bad := range []string{"notes.txt", "fw", "../../etc/passwd"} {
		if _, err := s.Save(bad, strings.NewReader("x")); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := s.Save("empty.bin", strings.NewReader("")); err == nil {
		t.Error("empty file accepted")
	}
	for _, id := range []string{"", "../x", "0123456789abcdef"} {
		if _, err := s.Get(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q) = %v", id, err)
		}
	}
}

func TestOnlyRecentFilesAreKept(t *testing.T) {
	s := New(t.TempDir())
	var first File
	for i := 0; i < keep+5; i++ {
		f, err := s.Save("fw.bin", strings.NewReader(strings.Repeat("x", i+1)))
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = f
		}
	}
	entries, _ := os.ReadDir(s.dir)
	if len(entries) != keep {
		t.Fatalf("%d files kept, want %d", len(entries), keep)
	}
	if _, err := s.Get(first.ID); err == nil {
		t.Fatal("the oldest upload was not pruned")
	}
}

// The same file uploaded again lands at the same path. A flash may be
// reading the copy there, and Windows refuses to replace an open file, so
// the existing copy stays; it counts as new for pruning.
func TestUploadingTheSameFileAgainKeepsTheCopyInUse(t *testing.T) {
	s := New(t.TempDir())
	first, err := s.SaveAny("app.bin", strings.NewReader("firmware"))
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(first.Path, old, old); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(first.Path)
	again, err := s.SaveAny("app.bin", strings.NewReader("firmware"))
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != first.ID || again.Path != first.Path {
		t.Fatalf("saved %+v, then %+v", first, again)
	}
	after, err := os.Stat(first.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Error("the file was replaced")
	}
	if time.Since(after.ModTime()) > time.Minute {
		t.Errorf("the file's time is still %v", after.ModTime())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(first.Path), ".upload-*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

// A folder that cannot be written is the bench's fault, not the caller's,
// and the store remembers it until an upload works again.
func TestAnUnwritableFolderIsNotTheCallersFault(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uploads")
	s := New(dir)
	// A file where the folder should be fails for every user, root too.
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var fe *folder.Error
	if _, err := s.Save("fw.bin", strings.NewReader("x")); !errors.As(err, &fe) || fe.Dir != dir {
		t.Fatalf("an upload without its folder: %v", err)
	}
	if s.Err() == nil {
		t.Fatal("the store forgot the failure")
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	// A caller that goes away says nothing about the folder.
	gone := errors.New("connection reset")
	if _, err := s.Save("fw.bin", io.MultiReader(strings.NewReader("x"), iotest.ErrReader(gone))); !errors.Is(err, gone) || errors.As(err, &fe) {
		t.Fatalf("a caller that went away: %v", err)
	}
	if _, err := s.Save("fw.bin", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if err := s.Err(); err != nil {
		t.Fatalf("the store still fails: %v", err)
	}
}
