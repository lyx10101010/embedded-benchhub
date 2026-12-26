// Package folder tells whether benchhub can write to the folders it keeps
// its files in: the configuration, the session logs and uploaded files. A
// copy put where its account may not write, such as Program Files on
// Windows, starts and shows its devices, and fails only when it saves.
package folder

import (
	"errors"
	"fmt"
	"os"
)

// Error is a failure to write to one of benchhub's own folders. Nothing in
// the request that ran into it can help: the bench PC has to be fixed.
type Error struct {
	// Dir is the folder.
	Dir string
	// Err is what the system said.
	Err error
}

// Error implements error.
func (e *Error) Error() string {
	return fmt.Sprintf("benchhub cannot write to its own folder %s; the owner of this hub has to fix that on the bench PC: %v", e.Dir, e.Err)
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

// Wrap makes err, met while writing to dir, an *Error. It leaves nil and an
// *Error as they are.
func Wrap(dir string, err error) error {
	if err == nil || errors.As(err, new(*Error)) {
		return err
	}
	return &Error{Dir: dir, Err: err}
}

// Check writes a small file to dir, which is created when missing, and
// deletes it. Only writing tells: permission bits say nothing about a
// Windows access list, a read-only mount or a full disk.
func Check(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Wrap(dir, err)
	}
	f, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return Wrap(dir, err)
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString("benchhub checks that it can write here\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return Wrap(dir, err)
}
