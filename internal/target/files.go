package target

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// Files are copied to and from a Linux board over an SSH console, on a
// channel of their own beside the shell (stream.Commander): nothing is
// typed into the shell and nothing shows in its output. The board needs
// only sh, cat, cp, mv, chmod, rm and wc, as BusyBox has them; md5sum,
// when it is there, checks a copy too.

// ErrFileTooLarge means a file on the board is larger than the caller
// takes.
var ErrFileTooLarge = errors.New("the file is too large")

// FileError is a file copy that failed on the board: what the board said.
type FileError struct {
	// Op is "writing" or "reading".
	Op   string
	Path string
	Err  error
}

// Error spells out each Op's message in full, so the page can translate
// it (server-i18n.js).
func (e *FileError) Error() string {
	if e.Op == "reading" {
		return fmt.Sprintf("reading %s on the board: %v", e.Path, e.Err)
	}
	return fmt.Sprintf("writing %s on the board: %v", e.Path, e.Err)
}

func (e *FileError) Unwrap() error { return e.Err }

// PutFileOptions describe a file to write on the board.
type PutFileOptions struct {
	// Path is where the file goes: an absolute path on the board.
	Path string
	Data []byte
	// Mode is the file's permissions in octal, like "755". Empty keeps
	// those of the file it replaces, or gives a new file the board's
	// default.
	Mode string
}

// FileResult says what was copied.
type FileResult struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	// MD5 is the md5 of the bytes copied, in hex.
	MD5 string `json:"md5"`
	// Checked says how the board's copy of a written file was checked:
	// "md5" when the board computed the same md5, "size" when it has no
	// md5sum.
	Checked string  `json:"checked,omitempty"`
	Seconds float64 `json:"seconds"`
}

// driverSSH is the driver of consoles that copy files.
const driverSSH = "ssh"

// fileSpec returns the console files are copied over: the one named, or
// the board's first SSH console.
func (t *Target) fileSpec(console string) (*ConsoleSpec, error) {
	if console == "" {
		for _, name := range t.order {
			if t.consoles[name].Driver == driverSSH {
				console = name
				break
			}
		}
		if console == "" {
			return nil, fmt.Errorf("%w: %s has no SSH console, and files are copied over SSH consoles only", stream.ErrUnsupported, t.Name)
		}
	}
	spec, err := t.liveSpec(console)
	if err != nil {
		return nil, err
	}
	if spec.Driver != driverSSH {
		driver := spec.Driver
		if driver == "" {
			driver = "serial"
		}
		return nil, fmt.Errorf("%w: files are copied over SSH consoles only, and %s is a %s console", stream.ErrUnsupported, console, driver)
	}
	return spec, nil
}

// checkPath refuses a path the scripts below cannot take.
func checkPath(p string) error {
	switch {
	case !strings.HasPrefix(p, "/"):
		return fmt.Errorf("give an absolute path on the board, like /tmp/%s", strings.TrimLeft(p, "/"))
	case strings.HasSuffix(p, "/"):
		return fmt.Errorf("%s is a directory: give the file's path, like %sname", p, p)
	case strings.ContainsAny(p, "\x00\r\n"):
		return errors.New("the path has a line break or a NUL in it")
	}
	return nil
}

var octalMode = regexp.MustCompile(`^[0-7]{3,4}$`)

// shellQuote quotes s for sh: nothing inside single quotes is special.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// What the scripts print when they give up. They are Go format strings,
// filled in here, so that the page can translate them as it does the
// server's own errors. A value in $… is the shell's, filled in on the board.
const (
	msgNoDir      = "%s: no such directory"
	msgIsDir      = "%s is a directory"
	msgGotBytes   = "the board got %s of %d bytes"
	msgOtherMD5   = "the board's copy has md5 %s, not %s"
	msgNoFile     = "%s: no such file"
	msgNotRegular = "%s is not a regular file"
)

// giveUp is sh that prints msg, a quoted shell word, on stderr and fails.
func giveUp(msg string) string { return "{ echo " + msg + " >&2; exit 1; }" }

// putScript writes stdin to path: into a file beside it first, which then
// replaces it. A program that runs from path is replaced, not written into
// ("Text file busy"), and a copy that stops halfway leaves path as it was.
// The new file takes over the mode and owner of the one it replaces. It
// prints "md5" when md5sum checked the copy against sum.
func putScript(p, mode, sum string, size int64) string {
	dir := path.Dir(p)
	var b strings.Builder
	fmt.Fprintf(&b, "p=%s\nd=%s\n", shellQuote(p), shellQuote(dir))
	fmt.Fprintf(&b, "[ -d \"$d\" ] || %s\n", giveUp(shellQuote(fmt.Sprintf(msgNoDir, dir))))
	fmt.Fprintf(&b, "[ -d \"$p\" ] && %s\n", giveUp(shellQuote(fmt.Sprintf(msgIsDir, p))))
	b.WriteString(`t="$d/.${p##*/}.benchhub"
rm -f "$t"
trap 'rm -f "$t"' EXIT
if [ -e "$p" ]; then cp -p "$p" "$t" || exit 1; fi
cat > "$t" || exit 1
`)
	if mode != "" {
		fmt.Fprintf(&b, "chmod %s \"$t\" || exit 1\n", mode)
	}
	fmt.Fprintf(&b, "n=$(wc -c < \"$t\") || exit 1\n[ $((n)) -eq %d ] || %s\n",
		size, giveUp(`"`+fmt.Sprintf(msgGotBytes, "$((n))", size)+`"`))
	if sum != "" {
		fmt.Fprintf(&b, "if command -v md5sum >/dev/null 2>&1; then\n  s=$(md5sum < \"$t\") || exit 1\n  case \"$s\" in %s*) echo md5 ;; *) %s ;; esac\nfi\n",
			sum, giveUp(`"`+fmt.Sprintf(msgOtherMD5, "${s%% *}", sum)+`"`))
	}
	b.WriteString(`mv -f "$t" "$p" || exit 1
trap - EXIT
`)
	return b.String()
}

// sizeScript prints the size of the regular file at p.
func sizeScript(p string) string {
	return fmt.Sprintf("p=%s\n[ -e \"$p\" ] || %s\n[ -f \"$p\" ] || %s\nn=$(wc -c < \"$p\") || exit 1\necho $((n))\n",
		shellQuote(p), giveUp(shellQuote(fmt.Sprintf(msgNoFile, p))), giveUp(shellQuote(fmt.Sprintf(msgNotRegular, p))))
}

// toucher keeps a long copy from counting as an idle holder.
type toucher struct {
	mu   sync.Mutex
	last time.Time
	f    func()
}

func (t *toucher) touch() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if time.Since(t.last) >= time.Second {
		t.last = time.Now()
		t.f()
	}
}

type touchReader struct {
	r io.Reader
	t *toucher
}

func (r touchReader) Read(p []byte) (int, error) {
	r.t.touch()
	return r.r.Read(p)
}

// cappedWriter keeps what is written to it up to max bytes and refuses
// more.
type cappedWriter struct {
	buf  bytes.Buffer
	max  int64
	over bool
	t    *toucher
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	w.t.touch()
	if int64(w.buf.Len()+len(p)) > w.max {
		w.over = true
		return 0, ErrFileTooLarge
	}
	return w.buf.Write(p)
}

// fileStart checks what every copy needs and takes the caller's session
// on the console, as console_exec does: control of it, and operate on
// the board. A person takes a free console on the fly.
func (t *Target) fileStart(ctx context.Context, a Actor, console, path string) (*ConsoleSpec, context.Context, context.CancelFunc, error) {
	spec, err := t.fileSpec(console)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := checkPath(path); err != nil {
		return nil, nil, nil, err
	}
	sctx, done, err := t.Session(ctx, a, spec.Console.Name(), a.Kind == KindHuman)
	if err != nil {
		return nil, nil, nil, err
	}
	return spec, sctx, done, nil
}

// boardErr is err as the caller sees it: a FileError when the board said
// no, err itself when the session ended (revoked, the caller gone) or
// the console closed.
func boardErr(sctx context.Context, op, path string, err error) error {
	if cause := context.Cause(sctx); cause != nil {
		return cause
	}
	if errors.Is(err, stream.ErrNotConnected) || errors.Is(err, stream.ErrUnsupported) || errors.Is(err, ErrFileTooLarge) {
		return err
	}
	return &FileError{Op: op, Path: path, Err: err}
}

// PutFile writes a file on the board through an SSH console (the first
// one when console is empty). It needs what console_exec needs.
func (t *Target) PutFile(ctx context.Context, a Actor, console string, opt PutFileOptions) (FileResult, error) {
	if len(opt.Data) > MaxTransfer {
		return FileResult{}, fmt.Errorf("the file is larger than %d MiB", MaxTransfer>>20)
	}
	sum := md5.Sum(opt.Data)
	return t.putFrom(ctx, a, console, opt.Path, opt.Mode, hex.EncodeToString(sum[:]), int64(len(opt.Data)), bytes.NewReader(opt.Data))
}

// putFrom is PutFile with the data read from r: size bytes whose md5 is
// sum ("" checks the size only).
func (t *Target) putFrom(ctx context.Context, a Actor, console, path, mode, sum string, size int64, r io.Reader) (FileResult, error) {
	if mode != "" && !octalMode.MatchString(mode) {
		return FileResult{}, fmt.Errorf("mode %q is not an octal mode like 755 or 0644", mode)
	}
	spec, sctx, done, err := t.fileStart(ctx, a, console, path)
	if err != nil {
		return FileResult{}, err
	}
	defer done()
	name := spec.Console.Name()
	start := time.Now()
	tc := &toucher{f: func() { t.touch(a) }}
	var out bytes.Buffer
	err = spec.Console.Command(sctx, putScript(path, mode, sum, size), touchReader{r: r, t: tc}, &out)
	if err != nil {
		err = boardErr(sctx, "writing", path, err)
		t.events.Add(Event{Kind: "transfer", Console: name, Actor: &a, Detail: fmt.Sprintf("putting %s failed: %v", path, err)})
		return FileResult{}, err
	}
	took := time.Since(start)
	res := FileResult{Path: path, Bytes: size, MD5: sum, Checked: "size", Seconds: took.Seconds()}
	if strings.TrimSpace(out.String()) == "md5" {
		res.Checked = "md5"
	}
	t.events.Add(Event{Kind: "transfer", Console: name, Actor: &a,
		Detail: fmt.Sprintf("put %s (%d bytes, md5 %s)", path, size, sum)})
	return res, nil
}

// GetFile reads a regular file of the board through an SSH console (the
// first one when console is empty), refusing one larger than max bytes
// (MaxTransfer when max is 0 or more). It needs what console_exec needs.
func (t *Target) GetFile(ctx context.Context, a Actor, console, path string, max int64) ([]byte, FileResult, error) {
	if max <= 0 || max > MaxTransfer {
		max = MaxTransfer
	}
	spec, sctx, done, err := t.fileStart(ctx, a, console, path)
	if err != nil {
		return nil, FileResult{}, err
	}
	defer done()
	name := spec.Console.Name()
	fail := func(err error) ([]byte, FileResult, error) {
		err = boardErr(sctx, "reading", path, err)
		t.events.Add(Event{Kind: "transfer", Console: name, Actor: &a, Detail: fmt.Sprintf("getting %s failed: %v", path, err)})
		return nil, FileResult{}, err
	}
	start := time.Now()
	var size bytes.Buffer
	if err := spec.Console.Command(sctx, sizeScript(path), nil, &size); err != nil {
		return fail(err)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(size.String()), 10, 64)
	if err != nil {
		return fail(fmt.Errorf("the board gave %q for its size", strings.TrimSpace(size.String())))
	}
	if n > max {
		return fail(fmt.Errorf("%w: %s is %d bytes, more than %d", ErrFileTooLarge, path, n, max))
	}
	// A log keeps growing: what cat finds may be more than wc counted.
	w := &cappedWriter{max: max, t: &toucher{f: func() { t.touch(a) }}}
	if err := spec.Console.Command(sctx, "cat "+shellQuote(path), nil, w); err != nil {
		if w.over {
			err = fmt.Errorf("%w: %s grew to more than %d bytes while it was read", ErrFileTooLarge, path, max)
		}
		return fail(err)
	}
	data := w.buf.Bytes()
	sum := md5.Sum(data)
	took := time.Since(start)
	res := FileResult{Path: path, Bytes: int64(len(data)), MD5: hex.EncodeToString(sum[:]), Seconds: took.Seconds()}
	t.events.Add(Event{Kind: "transfer", Console: name, Actor: &a,
		Detail: fmt.Sprintf("got %s (%d bytes, md5 %s)", path, res.Bytes, res.MD5)})
	return data, res, nil
}
