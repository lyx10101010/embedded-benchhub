package folder

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	if err := Check(dir); err != nil {
		t.Fatalf("a folder that can be made: %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("Check left %v behind", left)
	}

	// A file in the way fails for every user, root included.
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var fe *Error
	if err := Check(blocked); !errors.As(err, &fe) || fe.Dir != blocked {
		t.Fatalf("a file in the way: %v", err)
	}
}

func TestErrorSaysWhoseFolderItIs(t *testing.T) {
	err := Wrap("/opt/benchhub", &fs.PathError{Op: "open", Path: "/opt/benchhub/x", Err: fs.ErrPermission})
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("the cause is lost: %v", err)
	}
	want := "benchhub cannot write to its own folder /opt/benchhub; the owner of this hub has to fix that on the bench PC: open /opt/benchhub/x: permission denied"
	if got := err.Error(); !strings.HasPrefix(got, "benchhub cannot write") || got != strings.Replace(want, "permission denied", fs.ErrPermission.Error(), 1) {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if Wrap("x", nil) != nil {
		t.Fatal("no error became one")
	}
	if again := Wrap("/other", err); again != err {
		t.Fatalf("wrapped twice: %v", again)
	}
}
