// Package update finds benchhub's newest release on GitHub, downloads the
// archive for this platform and puts the program in it in place of the
// running one. It needs no server of its own: the releases API and the
// release downloads are GitHub's.
//
// The archive names and their layout are the ones scripts/package.sh makes;
// the two must change together.
package update

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Repo is the GitHub repository benchhub's releases are published in.
const Repo = "lyx10101010/embedded-benchhub"

// DefaultAPI is GitHub's REST API.
const DefaultAPI = "https://api.github.com"

// Limits on what is read from the network.
const (
	maxAPI     = 1 << 20   // the releases API answer
	maxSums    = 1 << 20   // SHA256SUMS
	maxArchive = 200 << 20 // one archive
	maxProgram = 300 << 20 // the program unpacked
)

var (
	// ErrNoAsset means the release has no archive for this platform.
	ErrNoAsset = errors.New("the release has no archive for this platform")
	// ErrChecksum means the archive does not match the release's
	// SHA256SUMS, or SHA256SUMS does not list it.
	ErrChecksum = errors.New("the download does not match the release's SHA256SUMS")
)

// Release is a published release.
type Release struct {
	// Version is the tag, for example "v0.2.0".
	Version string
	// URL is the release's page, with its notes.
	URL       string
	Published time.Time
	// assets maps file names to download addresses.
	assets map[string]string
}

// Client talks to GitHub. The zero value uses DefaultAPI and the default
// HTTP client, which honours HTTPS_PROXY.
type Client struct {
	// API is the base of the REST API; tests point it at a fake.
	API string
	// HTTP makes the requests.
	HTTP *http.Client
	// UserAgent names the caller; GitHub requires one.
	UserAgent string
}

func (c *Client) api() string {
	if c.API != "" {
		return strings.TrimRight(c.API, "/")
	}
	return DefaultAPI
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

// get fetches url and returns at most limit bytes of its body.
func (c *Client) get(ctx context.Context, url string, limit int64, accept string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	ua := c.UserAgent
	if ua == "" {
		ua = "benchhub-updater"
	}
	req.Header.Set("User-Agent", ua)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if int64(len(body)) > limit {
		return nil, resp.StatusCode, fmt.Errorf("%s: answer larger than %d bytes", url, limit)
	}
	return body, resp.StatusCode, nil
}

// Latest returns the newest published release; drafts and pre-releases
// are not considered.
func (c *Client) Latest(ctx context.Context) (Release, error) {
	body, status, err := c.get(ctx, c.api()+"/repos/"+Repo+"/releases/latest", maxAPI, "application/vnd.github+json")
	if err != nil {
		return Release{}, fmt.Errorf("asking GitHub for the latest release: %w", err)
	}
	switch {
	case status == http.StatusNotFound:
		return Release{}, errors.New("GitHub has no release of benchhub yet")
	case status == http.StatusForbidden || status == http.StatusTooManyRequests:
		return Release{}, fmt.Errorf("GitHub refused the request (HTTP %d); it allows 60 an hour from one address, try again later", status)
	case status != http.StatusOK:
		return Release{}, fmt.Errorf("asking GitHub for the latest release: HTTP %d", status)
	}
	var r struct {
		Tag       string    `json:"tag_name"`
		URL       string    `json:"html_url"`
		Published time.Time `json:"published_at"`
		Assets    []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return Release{}, fmt.Errorf("reading GitHub's answer: %w", err)
	}
	rel := Release{Version: r.Tag, URL: r.URL, Published: r.Published, assets: map[string]string{}}
	for _, a := range r.Assets {
		rel.assets[a.Name] = a.URL
	}
	return rel, nil
}

// AssetName is the archive of version for goos and goarch.
func AssetName(version, goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return "benchhub-" + version + "-" + goos + "-" + goarch + ext
}

// programName is the program's file name inside the archive.
func programName(goos string) string {
	if goos == "windows" {
		return "benchhub.exe"
	}
	return "benchhub"
}

// Download fetches the archive of rel for goos and goarch, checks it
// against the release's SHA256SUMS and writes the program in it to dst.
// Nothing is written when a check fails.
func (c *Client) Download(ctx context.Context, rel Release, goos, goarch, dst string) error {
	name := AssetName(rel.Version, goos, goarch)
	url, ok := rel.assets[name]
	if !ok {
		return fmt.Errorf("%w (%s)", ErrNoAsset, name)
	}
	sumsURL, ok := rel.assets["SHA256SUMS"]
	if !ok {
		return fmt.Errorf("%w: the release has no SHA256SUMS", ErrChecksum)
	}
	sums, status, err := c.get(ctx, sumsURL, maxSums, "")
	if err != nil || status != http.StatusOK {
		return fmt.Errorf("downloading SHA256SUMS: %v", errOrStatus(err, status))
	}
	want, ok := checksumOf(sums, name)
	if !ok {
		return fmt.Errorf("%w: it does not list %s", ErrChecksum, name)
	}
	archive, status, err := c.get(ctx, url, maxArchive, "")
	if err != nil || status != http.StatusOK {
		return fmt.Errorf("downloading %s: %v", name, errOrStatus(err, status))
	}
	got := sha256.Sum256(archive)
	if hex.EncodeToString(got[:]) != want {
		return fmt.Errorf("%w (%s)", ErrChecksum, name)
	}
	var program []byte
	if goos == "windows" {
		program, err = fromZip(archive, programName(goos))
	} else {
		program, err = fromTarGz(archive, programName(goos))
	}
	if err != nil {
		return fmt.Errorf("unpacking %s: %w", name, err)
	}
	return writeFile(dst, program)
}

func errOrStatus(err error, status int) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("HTTP %d", status)
}

var sumLine = regexp.MustCompile(`^([0-9a-fA-F]{64})\s+\*?(.+)$`)

// checksumOf finds name in a sha256sum listing.
func checksumOf(sums []byte, name string) (string, bool) {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		m := sumLine.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m != nil && m[2] == name {
			return strings.ToLower(m[1]), true
		}
	}
	return "", false
}

func fromZip(archive []byte, name string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	for _, f := range zr.File {
		if path.Base(f.Name) != name || f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return readLimited(rc)
	}
	return nil, fmt.Errorf("no %s in the archive", name)
}

func fromTarGz(archive []byte, name string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("no %s in the archive", name)
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && path.Base(h.Name) == name {
			return readLimited(tr)
		}
	}
}

func readLimited(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxProgram+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxProgram {
		return nil, errors.New("the program is larger than expected")
	}
	return b, nil
}

// writeFile writes an executable file completely or not at all.
func writeFile(dst string, data []byte) error {
	tmp := dst + ".part"
	if err := os.WriteFile(tmp, data, 0o755); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// OldPath is where Replace keeps the program it replaced.
func OldPath(exe string) string { return exe + ".old" }

// Replace puts the program at newPath in place of exe. The running program
// is renamed to OldPath(exe) rather than deleted, because Windows does not
// let a running program be deleted, only renamed; RemoveOld deletes it on
// the next start. If the new program cannot be moved in, the old one is
// put back.
func Replace(exe, newPath string) error {
	old := OldPath(exe)
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return fmt.Errorf("moving the running program aside: %w", err)
	}
	if err := os.Rename(newPath, exe); err != nil {
		if back := os.Rename(old, exe); back != nil {
			return fmt.Errorf("moving the new program in: %w; putting the old one back failed too: %v", err, back)
		}
		return fmt.Errorf("moving the new program in: %w", err)
	}
	return nil
}

// RemoveOld deletes the program an earlier Replace kept, if any.
func RemoveOld(exe string) {
	_ = os.Remove(OldPath(exe))
}

// FromRelease reports whether v is a release or a build made from one, as
// git describe names it: "vX.Y.Z-N-gHASH", "vX.Y.Z-dirty" or both. Such a
// build is updated like the release it is made from. Other development
// builds ("dev", a bare commit) are not updated.
func FromRelease(v string) bool {
	_, ok := releaseOf(v)
	return ok
}

// releaseOf returns the release that v is or is made from.
func releaseOf(v string) ([3]int, bool) {
	v = strings.TrimSuffix(v, "-dirty")
	if base, rest, ok := strings.Cut(v, "-"); ok {
		n, hash, ok := strings.Cut(rest, "-g")
		if !ok || !digits(n, "0123456789") || !digits(hash, "0123456789abcdef") {
			return [3]int{}, false
		}
		v = base
	}
	return parse(v)
}

func digits(s, set string) bool {
	return s != "" && strings.Trim(s, set) == ""
}

// AtLeast reports whether v is release ("0.11.0" or "v0.11.0") or a later
// one; a build made from a release counts as that release. Other
// development builds are not.
func AtLeast(v, release string) bool {
	r, ok1 := parse("v" + strings.TrimPrefix(release, "v"))
	c, ok2 := releaseOf(v)
	if !ok1 || !ok2 {
		return false
	}
	for i := range r {
		if c[i] != r[i] {
			return c[i] > r[i]
		}
	}
	return true
}

// Newer reports whether latest is a later release than current. A build
// made from a release counts as that release, so the next release replaces
// it; other development builds are never older.
func Newer(latest, current string) bool {
	l, ok1 := parse(latest)
	c, ok2 := releaseOf(current)
	if !ok1 || !ok2 {
		return false
	}
	for i := range l {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}

func parse(v string) ([3]int, bool) {
	var out [3]int
	rest, ok := strings.CutPrefix(v, "v")
	if !ok {
		return out, false
	}
	parts := strings.Split(rest, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || p == "" || (len(p) > 1 && p[0] == '0') {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
