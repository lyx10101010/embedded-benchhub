package webui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// TestThemeScriptServed checks that the page loads theme.js from <head>,
// before the stylesheet, and that the embedded file is served. The theme has
// to be set before the first paint, and the CSP forbids inline scripts, so a
// missing theme.js would show every page in the wrong theme for a moment.
func TestThemeScriptServed(t *testing.T) {
	srv := httptest.NewServer(Handler())
	defer srv.Close()

	get := func(path string) (*http.Response, string) {
		t.Helper()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d", path, resp.StatusCode)
		}
		return resp, string(body)
	}

	resp, page := get("/")
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Errorf("page served without the CSP")
	}
	head, _, ok := strings.Cut(page, "</head>")
	if !ok {
		t.Fatal("index.html has no </head>")
	}
	script := strings.Index(head, `<script src="theme.js"></script>`)
	style := strings.Index(head, `href="app.css"`)
	if script < 0 || style < 0 || script > style {
		t.Errorf("theme.js must be loaded in <head> before app.css")
	}

	resp, js := get("/theme.js")
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("theme.js served as %q", ct)
	}
	if !strings.Contains(js, "benchhub.theme") {
		t.Errorf("theme.js does not use the benchhub.theme storage key")
	}
}

// TestSettingsTabs checks that the settings dialog is split into tabs like
// the device dialog: every tab has its page, and every setting sits on
// exactly one page, so none is lost when the pages are hidden.
func TestSettingsTabs(t *testing.T) {
	data, err := files.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(data)
	start := strings.Index(page, `<dialog id="settings-dialog"`)
	if start < 0 {
		t.Fatal("index.html has no settings dialog")
	}
	dialog, _, _ := strings.Cut(page[start:], "</dialog>")

	var tabs []string
	for _, m := range regexp.MustCompile(`role="tab" data-tab="([a-z]+)"`).FindAllStringSubmatch(dialog, -1) {
		tabs = append(tabs, m[1])
	}
	panels := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)<section class="d-panel" id="s-panel-([a-z]+)".*?</section>`).FindAllStringSubmatch(dialog, -1) {
		panels[m[1]] = m[0]
	}
	if len(tabs) < 2 {
		t.Fatalf("settings dialog has %d tabs, want several", len(tabs))
	}
	for _, tab := range tabs {
		if _, ok := panels[tab]; !ok {
			t.Errorf("tab %q has no page s-panel-%s", tab, tab)
		}
	}
	if len(panels) != len(tabs) {
		t.Errorf("settings dialog has %d pages for %d tabs", len(panels), len(tabs))
	}
	for _, id := range []string{"s-idle", "s-update-check", "s-port", "s-agent-idle", "s-ssh", "s-ssh-port", "s-ssh-error", "s-tools", "s-tools-count", "s-version"} {
		n := 0
		for _, body := range panels {
			if strings.Contains(body, `id="`+id+`"`) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("setting %s is on %d pages, want 1", id, n)
		}
	}
}

// TestScriptFindsItsElements checks that every element app.js looks up by
// id is in index.html: a removed element would fail only when clicked.
func TestScriptFindsItsElements(t *testing.T) {
	page, err := files.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	js, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`\$\("([A-Za-z0-9_-]+)"\)`).FindAllStringSubmatch(string(js), -1) {
		if !strings.Contains(string(page), `id="`+m[1]+`"`) {
			t.Errorf("app.js uses #%s, which index.html lacks", m[1])
		}
	}
}

// TestBluetoothIsABenchPage checks that Bluetooth is no longer set up per
// device but has a page of its own: scan, connections and activity.
func TestBluetoothIsABenchPage(t *testing.T) {
	data, err := files.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(data)
	start := strings.Index(page, `<dialog id="device-dialog"`)
	dialog, _, _ := strings.Cut(page[start:], "</dialog>")
	if strings.Contains(dialog, `data-tab="ble"`) || strings.Contains(dialog, "Bluetooth") {
		t.Error("the device dialog still sets up Bluetooth")
	}
	for _, id := range []string{"open-ble", "ble-page", "ble-scan", "ble-found", "ble-conns", "ble-detail", "ble-events", "ble-off"} {
		if !strings.Contains(page, `id="`+id+`"`) {
			t.Errorf("index.html lacks #%s", id)
		}
	}
}

// TestSignInWithUsers checks that the page signs people in with a user
// name and password, keeps a token as the alternative, and has none of the
// shared role tokens left: share links, watch-only links, the one agent
// token and the bench-wide SSH keys.
func TestSignInWithUsers(t *testing.T) {
	data, err := files.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(data)
	js, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(page, `<dialog id="login"`)
	if start < 0 {
		t.Fatal("index.html has no sign-in dialog")
	}
	login, _, _ := strings.Cut(page[start:], "</dialog>")
	for _, id := range []string{"login-name", "login-pass", "token", "login-mode"} {
		if !strings.Contains(login, `id="`+id+`"`) {
			t.Errorf("the sign-in dialog lacks #%s", id)
		}
	}
	for _, id := range []string{"sign-out", "connect-agent", "s-agent-idle"} {
		if !strings.Contains(page, `id="`+id+`"`) {
			t.Errorf("index.html lacks #%s", id)
		}
	}
	for _, gone := range []string{"share-url", "viewer-url", "ssh-password", "s-ssh-keys", "data-rotate"} {
		if strings.Contains(page, gone) {
			t.Errorf("index.html still has %s", gone)
		}
	}
	for _, gone := range []string{"share_token", "viewer_token", "agent_token", "ssh_authorized_keys", `role === "viewer"`, "/admin/tokens/"} {
		if strings.Contains(string(js), gone) {
			t.Errorf("app.js still uses %s", gone)
		}
	}
}

// TestUsersAndGrants checks that administrators manage users from
// Settings, and grants from both sides with one row renderer: per board in
// the Users dialog and per user on the device dialog's Access tab. User
// names are not trusted, so the script never builds HTML from strings.
func TestUsersAndGrants(t *testing.T) {
	data, err := files.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(data)
	data, err = files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(data)
	dialog := func(id string) string {
		start := strings.Index(page, `<dialog id="`+id+`"`)
		if start < 0 {
			t.Fatalf("index.html has no #%s", id)
		}
		d, _, _ := strings.Cut(page[start:], "</dialog>")
		return d
	}
	if !strings.Contains(dialog("settings-dialog"), `id="open-users"`) {
		t.Error("Settings has no Users button")
	}
	for _, id := range []string{"users-body", "users-add", "users-token-value", "users-error"} {
		if !strings.Contains(dialog("users-dialog"), `id="`+id+`"`) {
			t.Errorf("the Users dialog lacks #%s", id)
		}
	}
	for _, id := range []string{"u-name", "u-kind", "u-admin", "u-ble", "u-password", "u-ssh-keys", "user-error"} {
		if !strings.Contains(dialog("user-dialog"), `id="`+id+`"`) {
			t.Errorf("the user form lacks #%s", id)
		}
	}
	device := dialog("device-dialog")
	if !strings.Contains(device, `data-tab="access"`) || !strings.Contains(device, `id="d-access"`) {
		t.Error("the device dialog has no Access tab")
	}
	for _, id := range []string{"f-default", "f-grants", "f-grant-add"} {
		if !strings.Contains(device, `id="`+id+`"`) {
			t.Errorf("the Access tab lacks #%s", id)
		}
	}
	if n := strings.Count(js, "grantRow({"); n < 2 {
		t.Errorf("grantRow is called %d times, want it shared by the Users dialog and the device dialog", n)
	}
	for _, want := range []string{"/grants`, { grants, revision: state.userGrantsRevision })", "body.access = "} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	for _, unsafe := range []string{"innerHTML", "insertAdjacentHTML", "outerHTML"} {
		if strings.Contains(js, unsafe) {
			t.Errorf("app.js uses %s", unsafe)
		}
	}
}

// TestStreamRefusalIsFinal checks that a console stream closed because the
// user may not watch it is not opened again, and that the reason shown is
// the closing stream's own: a refusal remembered from an earlier stream is
// forgotten when a new one says hello.
func TestStreamRefusalIsFinal(t *testing.T) {
	data, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(data)
	hello := strings.Index(js, `case "hello":`)
	end := strings.Index(js[hello:], "break;")
	if hello < 0 || end < 0 || !strings.Contains(js[hello:hello+end], `state.lastError = ""`) {
		t.Error(`the "hello" message does not forget the last stream error`)
	}
	for _, want := range []string{`ev.code === 1008 && ev.reason === "forbidden"`, "function mayWatch(c)"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}
