package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Credential is a sign-in the command line remembers for one hub: the
// session secret that benchhub login got, and the owner's name it was
// for. The password is never kept.
type Credential struct {
	Token string `json:"token"`
	Name  string `json:"name"`
}

// CredentialsPath is where benchhub login keeps its credentials: a file in
// the user's own configuration directory, not next to the program, so
// that it follows the person and not the installation.
func CredentialsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("no place for saved sign-ins: %w", err)
	}
	return filepath.Join(dir, "benchhub", "credentials.json"), nil
}

// NormalizeURL turns the address of a hub into the key its credential is
// kept under: scheme://host:port, with a lower-case host, the scheme's
// port when none is given, and no user, path or query. The scheme
// defaults to http.
func NormalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("no address")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("bad address: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	switch {
	case scheme != "http" && scheme != "https":
		return "", fmt.Errorf("bad address %q: the scheme must be http or https", raw)
	case u.Hostname() == "":
		return "", fmt.Errorf("bad address %q: no host", raw)
	case port == "" && scheme == "http":
		port = "80"
	case port == "":
		port = "443"
	}
	return scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port), nil
}

// readCredentials reads the file; a missing one is an empty store.
func readCredentials(file string) (map[string]Credential, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Credential{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]Credential{}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s is not valid (delete it and sign in again): %w", file, err)
	}
	return m, nil
}

// writeCredentials replaces the file in one step, so a crash leaves the
// old one, and never lets it be readable by others.
func writeCredentials(file string, m map[string]Credential) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".credentials-*") // created with mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

// LoadCredential returns the credential kept in file for the hub at
// hubURL. ok is false when there is none.
func LoadCredential(file, hubURL string) (c Credential, ok bool, err error) {
	key, err := NormalizeURL(hubURL)
	if err != nil {
		return Credential{}, false, err
	}
	m, err := readCredentials(file)
	if err != nil {
		return Credential{}, false, err
	}
	c, ok = m[key]
	return c, ok && c.Token != "", nil
}

// SaveCredential keeps c for the hub at hubURL in file, which is created
// private (the file 0600, its directory 0700) when it is missing. A file
// that cannot be read is not overwritten.
func SaveCredential(file, hubURL string, c Credential) error {
	key, err := NormalizeURL(hubURL)
	if err != nil {
		return err
	}
	m, err := readCredentials(file)
	if err != nil {
		return err
	}
	m[key] = c
	return writeCredentials(file, m)
}

// ForgetCredential removes what is kept for the hub at hubURL. Having
// nothing kept is not an error.
func ForgetCredential(file, hubURL string) error {
	key, err := NormalizeURL(hubURL)
	if err != nil {
		return err
	}
	m, err := readCredentials(file)
	if err != nil {
		return err
	}
	if _, ok := m[key]; !ok {
		return nil
	}
	delete(m, key)
	return writeCredentials(file, m)
}
