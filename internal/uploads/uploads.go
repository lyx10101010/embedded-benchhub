// Package uploads keeps firmware files that agents and people upload for
// flashing. Files are named by their content hash, so uploading the same
// image twice stores it once, and only the most recent files are kept.
package uploads

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/folder"
)

// MaxSize caps one upload.
const MaxSize = 64 << 20

// keep is how many files are kept.
const keep = 30

// Extensions J-Link Commander can load.
var allowed = map[string]bool{
	".hex": true, ".ihex": true, ".elf": true, ".axf": true, ".out": true, ".bin": true,
	".srec": true, ".s19": true, ".s28": true, ".s37": true, ".mot": true,
}

// File is a stored upload.
type File struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Size     int64     `json:"size"`
	SHA256   string    `json:"sha256"`
	Uploaded time.Time `json:"uploaded"`
	// Path is where the file lives on this machine.
	Path string `json:"-"`
}

// Store is a directory of uploads.
type Store struct {
	dir string
	mu  sync.Mutex
	// err is why the last upload could not be stored (Err).
	err error
}

// New uses dir, which the first upload creates when needed.
func New(dir string) *Store { return &Store{dir: dir} }

// Err says why the last upload could not be written to the store's folder;
// nil when it could.
func (s *Store) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// failed notes that writing to the folder failed and returns the error for
// the caller. An error that is not from a file, such as an upload the
// caller broke off, is returned as it is.
func (s *Store) failed(err error) error {
	if !errors.As(err, new(*fs.PathError)) && !errors.As(err, new(*os.LinkError)) {
		return err
	}
	err = folder.Wrap(s.dir, err)
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
	return err
}

// ErrNotFound means no upload has that id.
var ErrNotFound = errors.New("no uploaded file with that id; upload it first")

// CheckName validates a file name and returns its cleaned form.
func CheckName(name string) (string, error) {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	ext := strings.ToLower(filepath.Ext(name))
	if !allowed[ext] {
		return "", fmt.Errorf("unsupported firmware file %q: use .hex, .elf, .bin or .srec", name)
	}
	return cleanName(name), nil
}

// cleanName keeps the last path element of name and replaces characters
// that are awkward in file names.
func cleanName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			return r
		}
		return '_'
	}, name)
}

// Save stores the content read from r under name, which must be a
// firmware file a debug probe can load.
func (s *Store) Save(name string, r io.Reader) (File, error) {
	clean, err := CheckName(name)
	if err != nil {
		return File{}, err
	}
	return s.save(clean, r)
}

// SaveAny stores the content read from r under name, whatever kind of
// file it is: an image sent to a bootloader has no fixed extension.
func (s *Store) SaveAny(name string, r io.Reader) (File, error) {
	clean := cleanName(name)
	if strings.Trim(clean, "._") == "" {
		return File{}, errors.New("give the file a name")
	}
	return s.save(clean, r)
}

func (s *Store) save(clean string, r io.Reader) (File, error) {
	f, err := s.write(clean, r)
	if err != nil {
		return File{}, s.failed(err)
	}
	return f, nil
}

func (s *Store) write(clean string, r io.Reader) (File, error) {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return File{}, err
	}
	tmp, err := os.CreateTemp(s.dir, ".upload-*")
	if err != nil {
		return File{}, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, MaxSize+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return File{}, err
	}
	if n > MaxSize {
		return File{}, fmt.Errorf("file is larger than %d MiB", MaxSize>>20)
	}
	if n == 0 {
		return File{}, errors.New("file is empty")
	}
	sum := hex.EncodeToString(h.Sum(nil))
	id := sum[:16]
	path := filepath.Join(s.dir, id+"__"+clean)
	s.mu.Lock()
	defer s.mu.Unlock()
	// The id is the content's hash, so a file already at path holds these
	// bytes. A flash may have it open, and Windows refuses to replace an
	// open file: keep it.
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() || st.Size() != n {
		if err := os.Rename(tmp.Name(), path); err != nil {
			return File{}, err
		}
	}
	s.err = nil
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	s.pruneLocked()
	return File{ID: id, Name: clean, Size: n, SHA256: sum, Uploaded: now, Path: path}, nil
}

// Get returns the upload with the given id.
func (s *Store) Get(id string) (File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(id) != 16 || strings.ContainsAny(id, "/\\.") {
		return File{}, ErrNotFound
	}
	matches, _ := filepath.Glob(filepath.Join(s.dir, id+"__*"))
	if len(matches) == 0 {
		return File{}, ErrNotFound
	}
	st, err := os.Stat(matches[0])
	if err != nil {
		return File{}, ErrNotFound
	}
	name := strings.TrimPrefix(filepath.Base(matches[0]), id+"__")
	return File{ID: id, Name: name, Size: st.Size(), Uploaded: st.ModTime(), Path: matches[0]}, nil
}

// pruneLocked deletes all but the newest files.
func (s *Store) pruneLocked() {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	type f struct {
		path string
		mod  time.Time
	}
	var files []f
	for _, e := range entries {
		if e.IsDir() || !strings.Contains(e.Name(), "__") {
			continue
		}
		if info, err := e.Info(); err == nil {
			files = append(files, f{filepath.Join(s.dir, e.Name()), info.ModTime()})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.After(files[j].mod) })
	for i := keep; i < len(files); i++ {
		_ = os.Remove(files[i].path)
	}
}
