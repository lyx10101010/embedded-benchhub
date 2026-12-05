package client

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://localhost:7300":             "http://localhost:7300",
		"HTTP://LocalHost:7300/":            "http://localhost:7300",
		"localhost:7300":                    "http://localhost:7300",
		"http://Bench.example":              "http://bench.example:80",
		"https://bench.example/ui/x?q=1":    "https://bench.example:443",
		"http://user:pw@bench.example:81/a": "http://bench.example:81",
		"http://[::1]:7300/":                "http://[::1]:7300",
	} {
		got, err := NormalizeURL(in)
		if err != nil || got != want {
			t.Errorf("NormalizeURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "http://", "ftp://x:1"} {
		if got, err := NormalizeURL(in); err == nil {
			t.Errorf("NormalizeURL(%q) = %q, want an error", in, got)
		}
	}
}

func TestCredentialsRoundTrip(t *testing.T) {
	file := filepath.Join(t.TempDir(), "benchhub", "credentials.json")
	if _, ok, err := LoadCredential(file, "http://localhost:7300"); ok || err != nil {
		t.Fatalf("missing file: %v, %v", ok, err)
	}
	if err := SaveCredential(file, "HTTP://LOCALHOST:7300/", Credential{Token: "bhs_a", Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := SaveCredential(file, "http://other:7300", Credential{Token: "bhs_b", Name: "bob"}); err != nil {
		t.Fatal(err)
	}
	c, ok, err := LoadCredential(file, "http://localhost:7300")
	if err != nil || !ok || c.Token != "bhs_a" || c.Name != "alice" {
		t.Fatalf("load: %+v, %v, %v", c, ok, err)
	}
	if err := ForgetCredential(file, "http://localhost:7300"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := LoadCredential(file, "http://localhost:7300"); ok {
		t.Fatal("forgotten credential still found")
	}
	if c, ok, _ := LoadCredential(file, "http://other:7300"); !ok || c.Token != "bhs_b" {
		t.Fatalf("the other hub's credential was lost: %+v", c)
	}
	if err := ForgetCredential(file, "http://nowhere:1"); err != nil {
		t.Fatalf("forgetting nothing: %v", err)
	}
}

func TestCredentialsCorruptFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(file, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadCredential(file, "http://localhost:7300"); err == nil || !strings.Contains(err.Error(), file) {
		t.Fatalf("a corrupt file must be reported with its path: %v", err)
	}
	// Saving must not silently overwrite what it cannot read.
	if err := SaveCredential(file, "http://localhost:7300", Credential{Token: "bhs_a"}); err == nil {
		t.Fatal("saved over a corrupt file")
	}
}

func TestCredentialFileNotReadableByOthers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no permission bits; the profile directory is private")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "benchhub", "credentials.json")
	if err := SaveCredential(file, "http://localhost:7300", Credential{Token: "bhs_a", Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(file)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v, %v", st, err)
	}
	if st, err := os.Stat(filepath.Dir(file)); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("directory: %v, %v", st, err)
	}
	// Saving again keeps it private, also when it was loosened.
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SaveCredential(file, "http://localhost:7300", Credential{Token: "bhs_c"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(file); st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode after a second save: %v", st.Mode())
	}
}
