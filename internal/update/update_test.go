package update_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/update"
	"github.com/lyx10101010/embedded-benchhub/internal/update/updatetest"
)

func TestNewer(t *testing.T) {
	for _, tc := range []struct {
		latest, current string
		want            bool
	}{
		{"v0.2.0", "v0.1.0", true},
		{"v0.1.1", "v0.1.0", true},
		{"v1.0.0", "v0.9.9", true},
		{"v0.10.0", "v0.9.0", true}, // numbers, not text
		{"v0.1.0", "v0.1.0", false},
		{"v0.1.0", "v0.2.0", false},
		{"v0.2.0", "dev", false},
		{"v0.2.0", "fd92771", false},
		// A local build made from a release (git describe) is that release
		// and some commits: the next release replaces it, the same one not.
		{"v0.2.0", "v0.1.0-3-gabc1234", true},
		{"v0.2.0", "v0.1.0-dirty", true},
		{"v0.2.0", "v0.1.0-3-gabc1234-dirty", true},
		{"v0.1.0", "v0.1.0-3-gabc1234", false},
		{"v0.1.0", "v0.2.0-3-gabc1234", false},
		{"v0.2.0-1-gabc1234", "v0.1.0", false},
		{"v0.2.0", "v0.1.0-rc1", false},
		{"0.2.0", "v0.1.0", false},
		{"garbage", "v0.1.0", false},
	} {
		if got := update.Newer(tc.latest, tc.current); got != tc.want {
			t.Errorf("Newer(%q, %q) = %v, want %v", tc.latest, tc.current, got, tc.want)
		}
	}
}

func TestFromRelease(t *testing.T) {
	for v, want := range map[string]bool{
		"v0.1.0": true, "v0.1.0-3-gabc1234": true, "v0.1.0-dirty": true, "v0.1.0-3-gabc1234-dirty": true,
		"dev": false, "fd92771": false, "fd92771-dirty": false, "v0.1.0-rc1": false, "v0.1.0-3": false, "v0.1.0-3-g": false, "v0.1": false,
	} {
		if got := update.FromRelease(v); got != want {
			t.Errorf("FromRelease(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestAssetName(t *testing.T) {
	if got := update.AssetName("v0.2.0", "windows", "amd64"); got != "benchhub-v0.2.0-windows-amd64.zip" {
		t.Errorf("windows: %s", got)
	}
	if got := update.AssetName("v0.2.0", "linux", "arm64"); got != "benchhub-v0.2.0-linux-arm64.tar.gz" {
		t.Errorf("linux: %s", got)
	}
	if got := update.AssetName("v0.2.0", "darwin", "arm64"); got != "benchhub-v0.2.0-darwin-arm64.tar.gz" {
		t.Errorf("darwin: %s", got)
	}
}

func TestLatest(t *testing.T) {
	g := updatetest.New(t, "v0.2.0", []byte("new program"))
	rel, err := g.Client().Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "v0.2.0" || rel.URL != "https://example.invalid/releases/v0.2.0" || rel.Published.IsZero() {
		t.Errorf("release: %+v", rel)
	}

	g.SetNoRelease(true)
	if _, err := g.Client().Latest(context.Background()); err == nil || !strings.Contains(err.Error(), "no release") {
		t.Errorf("no release published: err = %v", err)
	}
}

func TestDownloadUnpacksTheProgramForThePlatform(t *testing.T) {
	g := updatetest.New(t, "v0.2.0", []byte("new program"))
	c := g.Client()
	rel, err := c.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, goos := range []string{"windows", "linux"} {
		dst := filepath.Join(dir, goos+".new")
		if err := c.Download(context.Background(), rel, goos, "amd64", dst); err != nil {
			t.Fatalf("%s: %v", goos, err)
		}
		got, err := os.ReadFile(dst)
		if err != nil || string(got) != "new program" {
			t.Errorf("%s: unpacked %q, %v", goos, got, err)
		}
		// A file has no executable bit on Windows.
		if st, _ := os.Stat(dst); goos == "linux" && runtime.GOOS != "windows" && st.Mode()&0o100 == 0 {
			t.Errorf("%s: the program is not executable: %v", goos, st.Mode())
		}
	}
}

func TestDownloadRefusesWhatDoesNotMatchTheChecksums(t *testing.T) {
	g := updatetest.New(t, "v0.2.0", []byte("new program"))
	g.SetSums(strings.Repeat("0", 64) + "  " + update.AssetName("v0.2.0", "linux", "amd64") + "\n")
	c := g.Client()
	rel, err := c.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "benchhub.new")
	if err := c.Download(context.Background(), rel, "linux", "amd64", dst); !errors.Is(err, update.ErrChecksum) {
		t.Fatalf("err = %v, want ErrChecksum", err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Errorf("a program that failed the check was written: %v", err)
	}

	// A release whose SHA256SUMS does not list the archive is refused too.
	g.SetSums(strings.Repeat("0", 64) + "  something-else.tar.gz\n")
	if err := c.Download(context.Background(), rel, "linux", "amd64", dst); !errors.Is(err, update.ErrChecksum) {
		t.Fatalf("unlisted archive: err = %v, want ErrChecksum", err)
	}
}

func TestDownloadWithoutAnArchiveForThePlatform(t *testing.T) {
	g := updatetest.New(t, "v0.2.0", []byte("new program"))
	c := g.Client()
	rel, err := c.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	err = c.Download(context.Background(), rel, "plan9", "amd64", filepath.Join(t.TempDir(), "x"))
	if !errors.Is(err, update.ErrNoAsset) {
		t.Fatalf("err = %v, want ErrNoAsset", err)
	}
}

func TestReplaceKeepsTheOldProgramUntilTheNextStart(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "benchhub")
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			return "<" + err.Error() + ">"
		}
		return string(b)
	}
	write(exe, "old")
	write(exe+".new", "new")
	if err := update.Replace(exe, exe+".new"); err != nil {
		t.Fatal(err)
	}
	if read(exe) != "new" || read(exe+".old") != "old" {
		t.Fatalf("after Replace: program %q, old %q", read(exe), read(exe+".old"))
	}
	update.RemoveOld(exe)
	if _, err := os.Stat(exe + ".old"); !os.IsNotExist(err) {
		t.Errorf("RemoveOld left the old program: %v", err)
	}

	// When the new program cannot be moved in, the old one is put back.
	if err := update.Replace(exe, filepath.Join(dir, "missing")); err == nil {
		t.Fatal("Replace with a missing program succeeded")
	}
	if read(exe) != "new" {
		t.Errorf("after a failed Replace the program is %q", read(exe))
	}
}

func TestAtLeast(t *testing.T) {
	for _, tc := range []struct {
		v    string
		want bool
	}{
		{"v0.11.0", true},
		{"v0.11.0-3-gabc123", true},
		{"v0.11.0-dirty", true},
		{"v0.12.0", true},
		{"v1.0.0", true},
		{"v0.10.1", false},
		{"v0.10.1-30-gabc123", false},
		{"dev", false},
		{"", false},
	} {
		for _, release := range []string{"v0.11.0", "0.11.0"} {
			if got := update.AtLeast(tc.v, release); got != tc.want {
				t.Errorf("AtLeast(%q, %q) = %v, want %v", tc.v, release, got, tc.want)
			}
		}
	}
}
