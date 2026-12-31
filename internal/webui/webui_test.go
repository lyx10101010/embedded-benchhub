package webui

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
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

// TestSettingsTabs checks that the settings are a page split into tabs
// like the device editor: every tab has its panel, every setting sits on
// exactly one panel, so none is lost when the panels are hidden, About &
// updates holds what the About dialog showed, and Save and Cancel are in
// the page's footer.
func TestSettingsTabs(t *testing.T) {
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
	settings := pageSection(t, page, "settings")

	var tabs []string
	for _, m := range regexp.MustCompile(`role="tab" data-tab="([a-z]+)"`).FindAllStringSubmatch(settings, -1) {
		tabs = append(tabs, m[1])
	}
	panels := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)<section class="d-panel" id="s-panel-([a-z]+)".*?</section>`).FindAllStringSubmatch(settings, -1) {
		panels[m[1]] = m[0]
	}
	if got, want := strings.Join(tabs, " "), "general account network tools mesh about"; got != want {
		t.Errorf("settings tabs are %q, want %q", got, want)
	}
	list := regexp.MustCompile(`const SETTINGS_TABS = \[([^\]]*)\]`).FindStringSubmatch(js)
	if list == nil || strings.Join(regexp.MustCompile(`[a-z]+`).FindAllString(list[1], -1), " ") != strings.Join(tabs, " ") {
		t.Error("app.js's SETTINGS_TABS do not match the settings tabs")
	}
	for _, tab := range tabs {
		if _, ok := panels[tab]; !ok {
			t.Errorf("tab %q has no panel s-panel-%s", tab, tab)
		}
	}
	if len(panels) != len(tabs) {
		t.Errorf("settings page has %d panels for %d tabs", len(panels), len(tabs))
	}
	for _, id := range []string{"s-idle", "s-update-check", "s-port", "s-agent-idle", "s-ssh", "s-ssh-port", "s-ssh-error", "s-tools", "s-tools-count", "s-listen",
		"ab-version", "ab-latest", "ab-checked", "ab-message", "ab-check", "ab-install",
		"s-mesh-name", "s-mesh-grace", "mesh-links", "mesh-hubs", "mesh-activity",
		"s-owner-name", "s-owner-pass", "s-owner-pass2", "s-owner-token-new", "s-owner-keys", "agents", "agent-name", "agent-token-box"} {
		n := 0
		for _, body := range panels {
			if strings.Contains(body, `id="`+id+`"`) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("setting %s is on %d panels, want 1", id, n)
		}
	}
	for _, id := range []string{"ab-version", "ab-check", "ab-install"} {
		if !strings.Contains(panels["about"], `id="`+id+`"`) {
			t.Errorf("#%s is not on About & updates", id)
		}
	}
	for _, id := range []string{"s-owner-name", "s-owner-pass", "s-owner-token-new", "s-owner-keys"} {
		if !strings.Contains(panels["account"], `id="`+id+`"`) {
			t.Errorf("#%s is not on Account", id)
		}
	}
	for _, id := range []string{"agents", "agent-name", "agent-token-box", "mcp-command", "mcp-json", "s-tools"} {
		if !strings.Contains(panels["tools"], `id="`+id+`"`) {
			t.Errorf("#%s is not on AI tools", id)
		}
	}
	_, foot, ok := strings.Cut(settings, `<footer class="page-foot">`)
	if !ok {
		t.Fatal("the settings page has no footer")
	}
	for _, id := range []string{"settings-error", "settings-cancel", "settings-save"} {
		if !strings.Contains(foot, `id="`+id+`"`) {
			t.Errorf("#%s is not in the settings page's footer", id)
		}
	}
	if strings.Contains(page, `id="open-users"`) {
		t.Error("the settings still have a Users button")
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
// device but has a page of its own, opened by its tab: scan, connections
// and activity.
func TestBluetoothIsABenchPage(t *testing.T) {
	data, err := files.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(data)
	editor := pageSection(t, page, "devices")
	if strings.Contains(editor, `data-tab="ble"`) || strings.Contains(editor, "Bluetooth") {
		t.Error("the device editor still sets up Bluetooth")
	}
	if !regexp.MustCompile(`<a [^>]*data-page="bluetooth" id="open-ble"`).MatchString(page) {
		t.Error("#open-ble is not the Bluetooth tab")
	}
	start := strings.Index(page, `<section class="page" id="page-bluetooth"`)
	if start < 0 {
		t.Fatal("index.html has no Bluetooth page")
	}
	ble := page[start:]
	if end := strings.Index(ble, "<dialog"); end >= 0 {
		ble = ble[:end]
	}
	for _, id := range []string{"ble-page", "ble-scan", "ble-found", "ble-conns", "ble-detail", "ble-events", "ble-off"} {
		if !strings.Contains(ble, `id="`+id+`"`) {
			t.Errorf("the Bluetooth page lacks #%s", id)
		}
	}
}

// TestTopTabsHavePages checks that every tab of the top bar has its page
// and every page its tab, and that app.js knows the same pages: a tab
// without a page would show nothing, and a page without a tab could only be
// reached by typing its address.
func TestTopTabsHavePages(t *testing.T) {
	data, err := files.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(data)
	js, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(page, `<nav id="tabs"`)
	if start < 0 {
		t.Fatal("index.html has no #tabs")
	}
	nav, _, _ := strings.Cut(page[start:], "</nav>")
	if !strings.Contains(nav, `role="tablist"`) {
		t.Error("#tabs is not a tablist")
	}
	tabs := map[string]bool{}
	for _, m := range regexp.MustCompile(`<a [^>]*>`).FindAllString(nav, -1) {
		name := regexp.MustCompile(`data-page="([a-z]+)"`).FindStringSubmatch(m)
		if name == nil {
			t.Errorf("tab %s has no data-page", m)
			continue
		}
		if !strings.Contains(m, `role="tab"`) || !strings.Contains(m, `href="#/`+name[1]+`"`) {
			t.Errorf("tab %s is not a tab linking to #/%s", m, name[1])
		}
		tabs[name[1]] = true
	}
	pages := map[string]bool{}
	for _, m := range regexp.MustCompile(`<section class="page" id="page-([a-z]+)"`).FindAllStringSubmatch(page, -1) {
		pages[m[1]] = true
		if !tabs[m[1]] {
			t.Errorf("page-%s has no tab", m[1])
		}
	}
	for name := range tabs {
		if !pages[name] {
			t.Errorf("tab %q has no page-%s", name, name)
		}
	}
	if len(tabs) != 6 {
		t.Errorf("the top bar has %d tabs, want 6", len(tabs))
	}
	if tabs["users"] {
		t.Error("the top bar still has a Users tab")
	}
	list := regexp.MustCompile(`const PAGES = \[([^\]]*)\]`).FindStringSubmatch(string(js))
	if list == nil {
		t.Fatal("app.js has no PAGES")
	}
	known := map[string]bool{}
	for _, m := range regexp.MustCompile(`"([a-z]+)"`).FindAllStringSubmatch(list[1], -1) {
		known[m[1]] = true
	}
	if len(known) != len(tabs) {
		t.Errorf("app.js knows %d pages, the top bar has %d tabs", len(known), len(tabs))
	}
	for name := range tabs {
		if !known[name] {
			t.Errorf("app.js does not know page %q", name)
		}
	}
}

// TestSignInAsOwner checks that the page signs the owner in with the
// password alone, keeps a token as the alternative, and has none of the
// old ways left: user names, share links, watch-only links, the one agent
// token and the bench-wide SSH keys.
func TestSignInAsOwner(t *testing.T) {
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
	for _, id := range []string{"login-pass", "token", "login-mode"} {
		if !strings.Contains(login, `id="`+id+`"`) {
			t.Errorf("the sign-in dialog lacks #%s", id)
		}
	}
	if strings.Contains(login, `id="login-name"`) {
		t.Error("the sign-in dialog still asks for a user name")
	}
	if !strings.Contains(funcBody(t, string(js), "onLogin"), `api("POST", "/api/v1/login", { password })`) {
		t.Error("onLogin does not send the password alone")
	}
	if !strings.Contains(page, `id="sign-out"`) {
		t.Error("index.html lacks #sign-out")
	}
	if !strings.Contains(pageSection(t, page, "connect"), `id="mcp-url"`) {
		t.Error("the Connect page lacks #mcp-url")
	}
	if !strings.Contains(pageSection(t, page, "settings"), `id="s-agent-idle"`) {
		t.Error("the Settings page lacks #s-agent-idle")
	}
	for _, gone := range []string{"share-url", "viewer-url", "ssh-password", "s-ssh-keys", "data-rotate"} {
		if strings.Contains(page, gone) {
			t.Errorf("index.html still has %s", gone)
		}
	}
	for _, gone := range []string{"share_token", "viewer_token", "agent_token", "ssh_authorized_keys", `role === "viewer"`, "/admin/tokens/", "/admin/users", "me.admin"} {
		if strings.Contains(string(js), gone) {
			t.Errorf("app.js still uses %s", gone)
		}
	}
}

// TestPageAlwaysSignsIn checks that the page has no passwordless mode:
// it never sends X-Benchhub-Local, has no "local" mode or "This machine"
// label, shows Sign out whoever is signed in, and names the signed-in user
// where it used to special-case the bench machine.
func TestPageAlwaysSignsIn(t *testing.T) {
	page, err := files.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	data, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(data)
	for _, gone := range []string{"X-Benchhub-Local", "state.mode", "This machine", `mode: "local"`} {
		if strings.Contains(js, gone) {
			t.Errorf("app.js still has %q", gone)
		}
	}
	if !regexp.MustCompile(`<button id="sign-out"`).MatchString(string(page)) {
		t.Error("index.html lacks #sign-out")
	}
	// Sign out starts hidden, until someone is signed in, and is then
	// shown for everyone: no condition on who they are.
	if got := strings.Count(js, `$("sign-out").hidden`); got != 1 || !strings.Contains(funcBody(t, js, "start"), `$("sign-out").hidden = false;`) {
		t.Error("start() must show Sign out unconditionally, and nothing else may touch its hidden state")
	}
	if got := funcBody(t, js, "isMe"); strings.Contains(got, "local") {
		t.Errorf("isMe special-cases local: %s", got)
	}
	if strings.Contains(js, `? "USER" :`) || strings.Contains(js, "+${device}") {
		t.Error("the SSH hint falls back to a placeholder user name")
	}
	// The person at another hub's bench machine (local@<hub>) is gone.
	for name, src := range map[string]string{"app.js": js, "index.html": string(page)} {
		if strings.Contains(src, "local@") {
			t.Errorf("%s still knows local@<hub>", name)
		}
	}
	// Only a finished setup sends the person to sign in; any other
	// conflict is shown in the setup dialog. The code goes with the
	// passwords.
	setup := funcBody(t, js, "onSetup")
	if strings.Contains(setup, "409") || !strings.Contains(setup, `err.code === "setup_done"`) {
		t.Errorf("onSetup must treat only the code setup_done as already set up: %s", setup)
	}
	if !regexp.MustCompile(`if \(err\.code === "setup_done"\) \{[^}]*"setup-code"`).MatchString(setup) {
		t.Error("onSetup must clear #setup-code when setup is already done")
	}
}

// TestSetupDialog checks the first-run dialog and the boot order: a token
// in the address, then a stored credential, then setup if the hub asks for
// it, then the sign-in dialog. The setup code from #setup= fills the
// dialog and is taken out of the address.
func TestSetupDialog(t *testing.T) {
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
	start := strings.Index(page, `<dialog id="setup"`)
	if start < 0 {
		t.Fatal("index.html has no setup dialog")
	}
	setup, _, _ := strings.Cut(page[start:], "</dialog>")
	for _, id := range []string{"setup-form", "setup-code", "setup-pass", "setup-pass2", "setup-error"} {
		if !strings.Contains(setup, `id="`+id+`"`) {
			t.Errorf("the setup dialog lacks #%s", id)
		}
	}
	if strings.Contains(setup, `id="setup-name"`) {
		t.Error("the setup dialog still asks for a name")
	}
	for _, want := range []string{"Set up this hub", "setup-code.txt"} {
		if !strings.Contains(setup, want) {
			t.Errorf("the setup dialog does not say %q", want)
		}
	}
	boot := funcBody(t, js, "boot")
	order := []string{`get("token")`, "loadToken()", `"/api/v1/setup"`, "askSetup(", "askLogin("}
	last := -1
	for _, want := range order {
		at := strings.Index(boot, want)
		if at < 0 || at < last {
			t.Errorf("boot() lacks %q, or has it out of order", want)
			continue
		}
		last = at
	}
	for _, want := range []string{`get("setup")`, "history.replaceState"} {
		if !strings.Contains(boot, want) {
			t.Errorf("boot() lacks %q", want)
		}
	}
	on := funcBody(t, js, "onSetup")
	for _, want := range []string{`api("POST", "/api/v1/setup", { code, password })`, "MIN_PASSWORD", "setup_done", "askLogin("} {
		if !strings.Contains(on, want) {
			t.Errorf("onSetup lacks %q", want)
		}
	}
}

// TestAgentsAndSharing checks that the users and grants are gone: the
// owner manages the agents on Settings → AI tools, where a token is shown
// once with the command that connects it, and shares each device by hub
// on the device editor's Sharing tab, sending the revision it loaded.
// Names are not trusted, so the script never builds HTML from strings.
func TestAgentsAndSharing(t *testing.T) {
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
	if strings.Contains(page, `id="page-users"`) || strings.Contains(page, "#/users") {
		t.Error("index.html still has the Users page")
	}
	for _, gone := range []string{"/admin/users", "/admin/mesh/users", "/admin/mesh/known", "access_revision", "grantRow", `"renamed"`, "name or name@hub", "mq-users", "ml-users"} {
		if strings.Contains(js, gone) {
			t.Errorf("app.js still has %q", gone)
		}
	}
	for _, want := range []string{
		`api("GET", "/api/v1/admin/agents")`,
		`api("POST", "/api/v1/admin/agents", { name })`,
		"/api/v1/admin/agents/${encodeURIComponent(a.id)}/token`",
		`api("DELETE", ` + "`/api/v1/admin/agents/${encodeURIComponent(a.id)}`)",
		`api("PATCH", "/api/v1/admin/owner", change)`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if !strings.Contains(funcBody(t, js, "removeAgent"), "confirm(") || !strings.Contains(funcBody(t, js, "newAgentToken"), "confirm(") {
		t.Error("an agent is removed, or its token replaced, without asking")
	}
	if !strings.Contains(funcBody(t, js, "saveOwner"), "saveToken(o.session);") {
		t.Error("a new password signs this page out: it must go on with the session the answer carries")
	}
	device := pageSection(t, page, "devices")
	if !strings.Contains(device, `data-tab="sharing"`) || !strings.Contains(device, `id="d-sharing"`) || strings.Contains(device, `id="d-access"`) {
		t.Error("the device editor has no Sharing tab, or still has Access")
	}
	for _, id := range []string{"f-agents", "f-share", "f-share-others"} {
		if !strings.Contains(device, `id="`+id+`"`) {
			t.Errorf("the Sharing tab lacks #%s", id)
		}
	}
	if _, rest, _ := strings.Cut(device, `<select id="f-agents">`); strings.Contains(strings.SplitN(rest, "</select>", 2)[0], `value="manage"`) {
		t.Error("this hub's agents are offered manage")
	}
	save := funcBody(t, js, "onSaveDevice")
	for _, want := range []string{"body.agents = ", "body.share = share;", "body.share_revision = state.shareRevision;"} {
		if !strings.Contains(save, want) {
			t.Errorf("onSaveDevice lacks %q", want)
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
	if hello < 0 {
		t.Fatal(`app.js has no case for the "hello" message`)
	}
	end := strings.Index(js[hello:], "break;")
	if end < 0 || !strings.Contains(js[hello:hello+end], `p.lastError = ""`) {
		t.Error(`the "hello" message does not forget the last stream error`)
	}
	for _, want := range []string{`ev.code === 1008 && ev.reason === "forbidden"`, "function mayWatch(c)"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}

// pageSection returns the page section page-<name> of index.html, up to
// the next page or dialog.
func pageSection(t *testing.T, page, name string) string {
	t.Helper()
	start := strings.Index(page, `<section class="page" id="page-`+name+`"`)
	if start < 0 {
		t.Fatalf("index.html has no page-%s", name)
	}
	rest := page[start+1:]
	end := len(rest)
	for _, next := range []string{`<section class="page"`, "<dialog"} {
		if i := strings.Index(rest, next); i >= 0 && i < end {
			end = i
		}
	}
	return page[start : start+1+end]
}

// TestDeviceEditorIsAPage checks that a device's settings are a page under
// Devices rather than a dialog: a tab per part with its panel, name and
// description on General, a footer with Save and Delete, and that leaving
// it with unsaved changes asks first.
func TestDeviceEditorIsAPage(t *testing.T) {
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
	if strings.Contains(page, `id="device-dialog"`) {
		t.Error("index.html still has the device dialog")
	}
	devices := pageSection(t, page, "devices")
	for _, id := range []string{"devices-rows", "device-form", "device-page-title", "device-open-console", "d-tabs", "device-error", "device-delete", "device-save"} {
		if !strings.Contains(devices, `id="`+id+`"`) {
			t.Errorf("the Devices page lacks #%s", id)
		}
	}
	if !strings.Contains(devices, `href="#/add"`) {
		t.Error("the Devices page has no link to Add device")
	}
	panels := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)<section class="d-panel" id="d-([a-z]+)".*?</section>`).FindAllStringSubmatch(devices, -1) {
		panels[m[1]] = m[0]
	}
	tabs := regexp.MustCompile(`role="tab" data-tab="([a-z]+)"`).FindAllStringSubmatch(devices, -1)
	var names []string
	for _, m := range tabs {
		names = append(names, m[1])
		if _, ok := panels[m[1]]; !ok {
			t.Errorf("tab %q has no panel d-%s", m[1], m[1])
		}
	}
	if got, want := strings.Join(names, " "), "general consoles probe power sharing"; got != want {
		t.Errorf("device editor tabs are %q, want %q", got, want)
	}
	list := regexp.MustCompile(`const DEVICE_TABS = \[([^\]]*)\]`).FindStringSubmatch(js)
	if list == nil || strings.Join(regexp.MustCompile(`[a-z]+`).FindAllString(list[1], -1), " ") != strings.Join(names, " ") {
		t.Error("app.js's DEVICE_TABS do not match the editor's tabs")
	}
	for _, id := range []string{"f-name", "f-description"} {
		if !strings.Contains(panels["general"], `id="`+id+`"`) {
			t.Errorf("#%s is not on the General tab", id)
		}
	}
	_, foot, ok := strings.Cut(devices, `<footer class="page-foot">`)
	if !ok {
		t.Error("the device editor has no footer")
	}
	for _, id := range []string{"device-error", "device-delete", "device-save"} {
		if !strings.Contains(foot, `id="`+id+`"`) {
			t.Errorf("#%s is not in the editor's footer", id)
		}
	}
	for _, want := range []string{`confirm(t("Discard your changes?"))`, "state.dirty ||", "if (!leaveOk()) return setAddress(prev);"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}

// TestAddDeviceIsATab checks that adding a device is the Add device tab's
// cards rather than a "+" button and an empty page, and that a new device's
// editor has an address of its own under Add device: #/devices/new/... must
// stay free for a device called new.
func TestAddDeviceIsATab(t *testing.T) {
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
	for _, id := range []string{"add-device", "empty-ports", "empty-refresh", "empty-manual", "empty-title", "empty-text", "empty", "add-open"} {
		if strings.Contains(page, `id="`+id+`"`) {
			t.Errorf("index.html still has #%s", id)
		}
	}
	add := pageSection(t, page, "add")
	for _, id := range []string{"add-ports", "add-refresh", "add-ssh", "add-empty"} {
		if !strings.Contains(add, `id="`+id+`"`) {
			t.Errorf("the Add device page lacks #%s", id)
		}
	}
	for _, want := range []string{"Found on this PC", "Other", "SSH console", "Empty device"} {
		if !strings.Contains(add, want) {
			t.Errorf("the Add device page lacks %q", want)
		}
	}
	console := pageSection(t, page, "console")
	if !strings.Contains(console, `id="no-devices"`) || !regexp.MustCompile(`<a id="no-devices-add"[^>]*href="#/add"`).MatchString(console) {
		t.Error("the console page has no message with a link to #/add for a bench without devices")
	}
	if strings.Contains(js, "devices/new") {
		t.Error("app.js still routes a new device to #/devices/new/...")
	}
	for _, want := range []string{`"/add/device/consoles"`, `"/add/device/general"`, `showPage(page, page === "add" && parts[1] === "device" ? "devices" : page)`} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}

// TestDialogsBecamePages checks that only the sign-in, memory, send-file
// and flash dialogs are left, besides the two that link hubs (Add a hub,
// and the confirmation of adding a request, which must show the hub's ID), that the version button leads the owner
// to About & updates, that closing the browser tab with unsaved changes
// asks first, and that a failure to list the serial ports is not taken for
// a bench without ports.
func TestDialogsBecamePages(t *testing.T) {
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
	var dialogs []string
	for _, m := range regexp.MustCompile(`<dialog id="([a-z-]+)"`).FindAllStringSubmatch(page, -1) {
		dialogs = append(dialogs, m[1])
	}
	if got, want := strings.Join(dialogs, " "), "memory-dialog notes-dialog send-dialog put-dialog get-dialog flash-dialog setup login mesh-add-dialog mesh-accept-dialog"; got != want {
		t.Errorf("dialogs are %q, want %q", got, want)
	}
	connect := pageSection(t, page, "connect")
	for _, id := range []string{"mcp-url", "connect-agents", "page-url", "ssh-command", "connect-address"} {
		if !strings.Contains(connect, `id="`+id+`"`) {
			t.Errorf("the Connect page lacks #%s", id)
		}
	}
	if !strings.Contains(page, `id="version-pop"`) {
		t.Error("index.html has no version box for agents")
	}
	for _, want := range []string{
		`if (state.owner) return go("/settings/about");`,
		"state.portsError = err.message;",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if !regexp.MustCompile(`window\.addEventListener\("beforeunload", \(e\) => \{\s*if \(!state\.dirty\) return;`).MatchString(js) {
		t.Error("closing the browser tab does not ask about unsaved changes")
	}
}

// funcBody returns the source of the function name in js, async or not, up
// to its closing brace at the indentation it starts at.
func funcBody(t *testing.T, js, name string) string {
	t.Helper()
	start := strings.Index(js, "\n  function "+name+"(")
	if start < 0 {
		start = strings.Index(js, "\n  async function "+name+"(")
	}
	if start < 0 {
		t.Fatalf("app.js has no function %s", name)
	}
	end := strings.Index(js[start:], "\n  }\n")
	if end < 0 {
		t.Fatalf("function %s has no end", name)
	}
	return js[start : start+end]
}

// TestSplitConsoles checks that the console page can show several consoles
// at once: the layouts in the menu's order, every one drawn by the
// stylesheet, the terminal made in one place only (each pane has its own),
// the layout menu in the sub-bar, layouts remembered per device, and that
// a bench without devices says so once, in the middle, not also in the
// device list, and that the Activity timeline is fed by any live pane
// without showing an event twice.
func TestSplitConsoles(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := files.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	page, js, css := read("index.html"), read("app.js"), read("app.css")

	var layouts []string
	for _, m := range regexp.MustCompile(`\{ id: "([^"]+)", panes: (\d), label: tKey\("[^"]+"\) \}`).FindAllStringSubmatch(js, -1) {
		layouts = append(layouts, m[1]+":"+m[2])
		if m[1] != "1" && !strings.Contains(css, `.panes[data-layout="`+m[1]+`"]`) {
			t.Errorf("app.css does not lay out the panes for layout %q", m[1])
		}
	}
	if got, want := strings.Join(layouts, " "), "1:1 2-side:2 2-stack:2 3:3 4:4"; got != want {
		t.Errorf("layouts are %q, want %q", got, want)
	}

	if n := strings.Count(js, "new Terminal("); n != 1 {
		t.Errorf("app.js makes terminals in %d places, want 1 (in makePane)", n)
	}
	if !strings.Contains(funcBody(t, js, "makePane"), "new Terminal(") {
		t.Error("the terminal is not made by makePane")
	}
	for _, want := range []string{"new ResizeObserver(", `"benchhub.panes." + name`, "layoutsFor(currentTarget())"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}

	console := pageSection(t, page, "console")
	sub := console[strings.Index(console, `id="sub-bar"`):strings.Index(console, `id="stage"`)]
	for _, id := range []string{"console-tabs", "layout-btn", "layout-menu"} {
		if !strings.Contains(sub, `id="`+id+`"`) {
			t.Errorf("the console sub-bar lacks #%s", id)
		}
	}
	if !strings.Contains(console, `id="panes"`) || strings.Contains(console, `id="term"`) {
		t.Error("the console page must hold #panes instead of a single #term")
	}

	// Any live pane feeds the timeline, so that it goes on while the
	// first pane's stream is down; an event two streams bring is shown
	// once, and a replay after every stream ended starts it afresh.
	if !strings.Contains(funcBody(t, js, "timelineEvent"), "if (e.seq <= state.eventSeq) return false;") {
		t.Error("timelineEvent does not leave out events the timeline shows already")
	}
	for _, want := range []string{
		"if (!timelineEvent(m.event)) break;",
		"if (!state.panes.some((x) => x !== p && x.live)) clearTimeline();",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if strings.Contains(js, "p === state.panes[0]") {
		t.Error("only the first pane feeds the page: the timeline stops when its stream ends")
	}

	if strings.Contains(funcBody(t, js, "renderDeviceList"), "No devices") {
		t.Error("the device list repeats that there are no devices")
	}
}

// TestTerminalCopyAndPaste checks the terminal menu and the keys that copy
// and paste: the menu sits with the device's view buttons, so that people
// who may only watch have it too; its settings are this browser's, for
// every device; the terminal's key handler asks terminalKey first; and the
// page has one way of writing to the clipboard, which works without the
// clipboard API on a hub reached over plain http.
func TestTerminalCopyAndPaste(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := files.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	page, js := read("index.html"), read("app.js")

	view := page[strings.Index(page, `id="view-cluster"`):]
	view = view[:strings.Index(view, `id="edit-device"`)]
	for _, id := range []string{"term-btn", "term-menu", "t-copy-select", "t-win-keys"} {
		if !strings.Contains(view, `id="`+id+`"`) {
			t.Errorf("the terminal menu before the device settings button lacks #%s", id)
		}
	}
	if !strings.Contains(js, `const TERM_KEY = "benchhub.term";`) {
		t.Error("the terminal settings are not kept under benchhub.term")
	}

	keys := funcBody(t, js, "makePane")
	keys = keys[strings.Index(keys, "attachCustomKeyEventHandler"):]
	if i, j := strings.Index(keys, "terminalKey(e, term)"), strings.Index(keys, "e.key === \"Backspace\""); i < 0 || j < 0 || i > j {
		t.Error("the terminal's key handler does not ask terminalKey before handling other keys")
	}
	tk := funcBody(t, js, "terminalKey")
	for _, want := range []string{`k === "c" ? "copy"`, `k === "v" ? "paste"`, "term.getSelection()", "!termSettings.copyOnSelect", "termSettings.winKeys", "isMac"} {
		if !strings.Contains(tk, want) {
			t.Errorf("terminalKey lacks %q", want)
		}
	}

	// Pasting: several lines are asked about unless the shell waits for
	// Enter, a serial console may get it slowly, and both typing and
	// leaving the console stop a slow paste.
	pane := funcBody(t, js, "makePane")
	for _, want := range []string{
		`p.box.addEventListener("paste"`,
		"pasteAllowed(p, text)",
		`consoleDriver(p) === "serial"`,
		"pastePaced(p, text, pace)",
		"p.stopPaste?.();\n      sendInput(p, data);",
		"p.disconnect = () => {\n      p.stopPaste?.();",
	} {
		if !strings.Contains(pane, want) {
			t.Errorf("makePane lacks %q", want)
		}
	}
	for _, want := range []string{"termSettings.confirmPaste", "p.term.modes.bracketedPasteMode", "confirm("} {
		if !strings.Contains(funcBody(t, js, "pasteAllowed"), want) {
			t.Errorf("pasteAllowed lacks %q", want)
		}
	}
	if !strings.Contains(funcBody(t, js, "pastePaced"), "sendInput(p, chunk)") {
		t.Error("a slow paste does not send through sendInput, which refuses keys the user may not type")
	}

	// The font size is the menu's, for new panes too; saving joins the
	// lines the terminal wrapped and names the file after the board and
	// console, without the '/' of a board of another hub.
	for _, id := range []string{"t-font-size", "t-save", "t-clear"} {
		if !strings.Contains(view, `id="`+id+`"`) {
			t.Errorf("the terminal menu lacks #%s", id)
		}
	}
	if !strings.Contains(pane, "fontSize: termSettings.fontSize,") {
		t.Error("a new pane does not take the font size from the terminal settings")
	}
	save := funcBody(t, js, "saveOutput")
	for _, want := range []string{"p.term.buffer.normal", "line.isWrapped", `.replace(/[^\w.-]/g, "_")`, "a.download = name"} {
		if !strings.Contains(save, want) {
			t.Errorf("saveOutput lacks %q", want)
		}
	}

	// Searching the output: the search addon is vendored with its
	// license, loaded after xterm.js, used by every pane, and opened by
	// Ctrl+Shift+F and the menu.
	xterm, search := strings.Index(page, `<script src="vendor/xterm.js">`), strings.Index(page, `<script src="vendor/addon-search.js">`)
	if xterm < 0 || search < xterm || search > strings.Index(page, `<script src="app.js">`) {
		t.Error("index.html does not load vendor/addon-search.js between xterm.js and app.js")
	}
	for _, f := range []string{"vendor/addon-search.js", "vendor/LICENSE.addon-search"} {
		if _, err := files.ReadFile("static/" + f); err != nil {
			t.Errorf("%s is not embedded: %v", f, err)
		}
	}
	for _, want := range []string{"new SearchAddon.SearchAddon()", "makeFind(p)", "p.openFind()"} {
		if !strings.Contains(pane, want) {
			t.Errorf("makePane lacks %q", want)
		}
	}
	if !strings.Contains(tk, `k === "f" ? "search"`) || !strings.Contains(view, `id="t-search"`) {
		t.Error("neither Ctrl+Shift+F nor the terminal menu opens the search")
	}

	if n := strings.Count(js, `document.execCommand("copy")`); n != 2 || !strings.Contains(funcBody(t, js, "writeClipboard"), `document.execCommand("copy")`) {
		t.Errorf("app.js copies with execCommand in %d places; only writeClipboard should, twice", n)
	}
	if !strings.Contains(funcBody(t, js, "copy"), "await writeClipboard(text)") {
		t.Error("copy() does not use writeClipboard")
	}
}

// TestPanesResize checks that the lines between console panes can be
// dragged: every layout of several panes takes its column and row shares
// from the variables the lines set, the lines are separators the keyboard
// can move too, and where they are is remembered with the device's layout
// and read back only when it is a share a pane can live with.
func TestPanesResize(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := files.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	js, css := read("app.js"), read("app.css")
	for layout, want := range map[string][]string{
		"2-side":  {"var(--col-a, 1fr)", "var(--col-b, 1fr)"},
		"2-stack": {"var(--row-a, 1fr)", "var(--row-b, 1fr)"},
		"4":       {"var(--col-a, 1fr)", "var(--row-a, 1fr)"},
	} {
		i := strings.Index(css, `.panes[data-layout="`+layout+`"]`)
		if i < 0 {
			t.Errorf("app.css does not lay out layout %q", layout)
			continue
		}
		rule := css[i : i+strings.Index(css[i:], "}")]
		for _, w := range want {
			if !strings.Contains(rule, w) {
				t.Errorf("layout %q does not size its panes with %s: %s", layout, w, rule)
			}
		}
	}
	if !strings.Contains(css, ".pane-split[data-axis=\"col\"]") || !strings.Contains(css, ".pane-split[data-axis=\"row\"]") {
		t.Error("app.css does not style the lines between panes")
	}
	line := funcBody(t, js, "makeSplitLine")
	for _, want := range []string{`"separator"`, `"pointerdown"`, "setPointerCapture", `"dblclick"`, `"keydown"`, "savePanes()"} {
		if !strings.Contains(line, want) {
			t.Errorf("makeSplitLine lacks %s", want)
		}
	}
	if !strings.Contains(funcBody(t, js, "savePanes"), "split: state.split") {
		t.Error("savePanes does not remember where the lines are")
	}
	open := funcBody(t, js, "openPanes")
	for _, want := range []string{"saved.split", "f >= SPLIT_MIN && f <= 1 - SPLIT_MIN", "applySplit()"} {
		if !strings.Contains(open, want) {
			t.Errorf("openPanes lacks %q", want)
		}
	}
	if !strings.Contains(funcBody(t, js, "applyLayout"), "placeSplits()") {
		t.Error("applyLayout does not lay the lines over the new layout's gaps")
	}
}

// TestUnsavedWorkOutlivesASignOut checks that an ended session does not
// reload a page with unsaved changes: the sign-in dialog opens over it and
// the request fails with a message, and signing in again as the same user
// keeps the page. A user whose profile saved but whose Boards table was
// refused is told so, with only the Boards table left unsaved.
func TestUnsavedWorkOutlivesASignOut(t *testing.T) {
	data, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(data)
	api := funcBody(t, js, "api")
	for _, want := range []string{
		`if (res.status === 401 && state.you && path !== "/api/v1/login" && path !== "/api/v1/setup") {`,
		"if (!state.dirty) {\n        location.reload();",
		`if (!$("login").open) askLogin(() => t(SIGNED_OUT));`,
		"const err = new Error(t(SIGNED_OUT));",
	} {
		if !strings.Contains(api, want) {
			t.Errorf("api() lacks %q", want)
		}
	}
	login := funcBody(t, js, "onLogin")
	again := strings.Index(login, "if (state.you) {")
	start := strings.Index(login, "start(me);")
	if again < 0 || start < 0 || again > start {
		t.Error("signing in again over unsaved changes starts the page afresh")
	}
}

// TestPagesLeaveNothingBehind checks that a token shown on Settings is
// taken out when the page is left, and that a device's remembered
// split layout follows a rename and goes with a delete.
func TestPagesLeaveNothingBehind(t *testing.T) {
	data, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(data)
	if !regexp.MustCompile(`if \(page !== "settings"\) \{\s*hideAgentToken\(\);\s*hideOwnerToken\(\);`).MatchString(funcBody(t, js, "route")) {
		t.Error("leaving Settings leaves a token in it")
	}
	hide := funcBody(t, js, "hideAgentToken") + funcBody(t, js, "hideOwnerToken")
	for _, id := range []string{"agent-token", "mcp-command", "mcp-json", "s-owner-token"} {
		if !strings.Contains(hide, `$("`+id+`").textContent = "";`) {
			t.Errorf("hiding the tokens does not empty #%s", id)
		}
	}
	if !strings.Contains(funcBody(t, js, "onSaveDevice"), "remember(panesKey(saved.name), panes);") {
		t.Error("a renamed device forgets its split layout")
	}
	if !strings.Contains(funcBody(t, js, "onDeleteDevice"), "remember(panesKey(name), null);") {
		t.Error("a deleted device's split layout is left behind")
	}
}

// TestPollsKeepWhatIsShown checks that the lists drawn again on every poll
// are replaced only when what they show changes, so that keyboard focus and
// clicks survive the poll.
func TestPollsKeepWhatIsShown(t *testing.T) {
	data, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(data)
	if !strings.Contains(funcBody(t, js, "showNodes"), "if (shownKeys.get(box) === key) return;") {
		t.Error("showNodes replaces what is shown already")
	}
	for _, name := range []string{"renderDeviceList", "renderDeviceRows", "renderAddPorts"} {
		body := funcBody(t, js, name)
		if !strings.Contains(body, "showNodes(") || strings.Contains(body, "replaceChildren(") {
			t.Errorf("%s replaces its list on every poll", name)
		}
	}
}

// TestNothingCoversTheControls checks that toasts rise above an editor's
// footer, that the console's hints sit below the pane headers when there
// are several panes, and that About & updates has no Save button.
func TestNothingCoversTheControls(t *testing.T) {
	data, err := files.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(data)
	for _, want := range []string{
		"body:has(.page:not([hidden]) > form:not([hidden]) > .page-foot:not([hidden])) .toasts { bottom:",
		`.panes:not([data-layout="1"]) > :is(.focus-hint, .offline-hint) { top:`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lacks %q", want)
		}
	}
	data, err = files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(funcBody(t, string(data), "showSettingsTab"), `$("settings-form").querySelector(".page-foot").hidden = name === "about";`) {
		t.Error("About & updates shows the settings' Save and Cancel")
	}
}

// TestControlPerPane checks that the page shows and takes control per
// console: each pane knows its console's holder, the header acts on the
// focused pane's console with a menu for the whole board, and the device
// list says "Shared" when several actors hold parts of a board. The board-
// wide helpers of one holder per board are gone.
func TestControlPerPane(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := files.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	page, js := read("index.html"), read("app.js")
	for _, want := range []string{
		"function consoleHolder(",
		"function holdsConsole(",
		"function holdsBoard(",
		`scope: "board"`,
		"Take the whole board",
		"Release everything",
		"Shared",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if !strings.Contains(page, `id="control-menu"`) {
		t.Error(`index.html lacks id="control-menu"`)
	}
	for _, gone := range []string{"function heldByOther(", "function holdsControl("} {
		if strings.Contains(js, gone) {
			t.Errorf("app.js still has %q: control is held per console", gone)
		}
	}
}

// TestMeshPage checks that the page knows the mesh: Settings → Mesh with
// the hub's name and ID, requests to link, its links, the add dialogs, the
// hubs it reaches and the mesh activity; boards of other hubs, whose settings are on their own
// hub; the level of all other hubs on the Sharing tab; and the banner of a
// pane whose link went down.
func TestMeshPage(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := files.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	page, js := read("index.html"), read("app.js")
	for _, want := range []string{`data-tab="mesh"`, `id="s-mesh-name"`, `id="mesh-links"`, `id="mesh-link-add"`,
		`id="mesh-hubs"`, `id="mesh-activity"`, `id="remote-note"`, `id="f-share-others"`} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html lacks %s", want)
		}
	}
	for _, want := range []string{"/api/v1/mesh/hubs", "/api/v1/admin/mesh", "state.hub", "This board's settings are on ", "is down; reconnecting"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if !strings.Contains(page, "All other hubs") {
		t.Error(`index.html does not say "All other hubs"`)
	}
	if !strings.Contains(pageSection(t, page, "settings"), "Boards of every hub the links reach show as hub/board.") {
		t.Error("Settings → Mesh does not say how boards of linked hubs are named")
	}
	if !strings.Contains(pageSection(t, page, "devices"), `id="f-share-others"`) {
		t.Error("#f-share-others is not in the device editor")
	}
}

// TestRemoteBoardsLeaveNothingLocal checks that a board of another hub
// offers nothing that acts on this machine (its settings button, the
// command that attaches GDB to a local port), and that an update does not
// reload the page over a token shown once.
func TestRemoteBoardsLeaveNothingLocal(t *testing.T) {
	data, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(data)
	// Only the owner attaches a debugger; an agent with operate sees no
	// GDB button either.
	if !strings.Contains(funcBody(t, js, "renderProbe"), `gdb.hidden = !p.gdb_port || viewer || !!tg.hub || !state.owner;`) {
		t.Error("a board of another hub, or an agent, is offered a GDB command for a port on this machine")
	}
	if !strings.Contains(funcBody(t, js, "renderHeader"), `$("edit-device").hidden = !state.owner || !!tg.hub;`) {
		t.Error("a board of another hub offers its settings button")
	}
	if !strings.Contains(funcBody(t, js, "reloadIfUpdated"), `!$("agent-token-box").hidden`) {
		t.Error("an update reloads the page over a token shown once")
	}
}

// TestAnotherHubsPeopleAreNotYou checks how the page tells the signed-in
// user from the people of a board's hub. That hub reports its own owner
// and agents with no origin, as this hub reports its own, so on its
// boards only an actor with this hub's ID as origin is the user.
func TestAnotherHubsPeopleAreNotYou(t *testing.T) {
	data, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(data)
	isMe := funcBody(t, js, "isMe")
	for _, want := range []string{
		`function isMe(a, hub = currentTarget()?.hub)`,
		`if (!hub) return sameActor(a, self);`,
		`return !!state.hubId && sameActor(a, { ...self, origin_id: state.hubId });`,
	} {
		if !strings.Contains(isMe, want) {
			t.Errorf("isMe lacks %q:\n%s", want, isMe)
		}
	}
	if strings.Contains(isMe, "state.you") {
		t.Error("isMe trusts state.you, which the last stream's hello set for whichever board")
	}
	if !strings.Contains(funcBody(t, js, "start"), `state.hubId = me.hub_id || "";`) {
		t.Error("start() does not learn this hub's ID from whoami")
	}
	// The device list judges each board by its own hub, not the shown one.
	for fn, want := range map[string][]string{
		"controlText": {`isMe(holders[0], hub)`, `isMe(c.holder, hub)`},
		"holderLabel": {`isMe(h, hub)`, `actorName(h, hub)`},
		"actorName":   {`const origin = a.origin || (a.origin_id ? "" : hub);`},
		"holdersOf":   {`sameActor(a, c.holder)`},
		"ownerName":   {`isMe(a, "")`},
	} {
		body := funcBody(t, js, fn)
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q", fn, w)
			}
		}
	}
}

// TestMeshPageHasNoSecret checks that links use hub IDs: neither the page
// nor the script has an element, function or word about a shared secret.
func TestMeshPageHasNoSecret(t *testing.T) {
	for _, name := range []string{"index.html", "app.js", "app.css"} {
		data, err := files.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if i := strings.Index(strings.ToLower(string(data)), "secret"); i >= 0 {
			t.Errorf("%s still says %q", name, string(data)[max(0, i-30):i+30])
		}
	}
}

// TestMeshLinkingPage checks the elements of the flow that links two hubs:
// the discovery switch and the ID with its Copy button on This hub, the
// requests' box, the Add a hub dialog with its nearby list, the dialog
// that confirms adding a request, the Settings tab's dot and the polling
// that feeds it for the owner only.
func TestMeshLinkingPage(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := files.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	page, js := read("index.html"), read("app.js")
	mesh := pageSection(t, page, "settings")
	for _, id := range []string{"s-mesh-discovery", "s-mesh-id", "s-mesh-id-copy", "mesh-requests", "mesh-links", "mesh-link-add", "ml-address", "ml-off"} {
		if !strings.Contains(mesh, `id="`+id+`"`) {
			t.Errorf("Settings → Mesh lacks #%s", id)
		}
	}
	if !strings.Contains(mesh, `id="settings-dot"`) && !strings.Contains(page, `id="settings-dot"`) {
		t.Error("the Settings tab has no dot for requests")
	}
	add := regexp.MustCompile(`(?s)<dialog id="mesh-add-dialog".*?</dialog>`).FindString(page)
	for _, id := range []string{"mesh-nearby", "ma-id", "ma-address", "ma-go", "ma-error"} {
		if !strings.Contains(add, `id="`+id+`"`) {
			t.Errorf("the Add a hub dialog lacks #%s", id)
		}
	}
	accept := regexp.MustCompile(`(?s)<dialog id="mesh-accept-dialog".*?</dialog>`).FindString(page)
	for _, id := range []string{"mq-id", "mq-go", "mq-error"} {
		if !strings.Contains(accept, `id="`+id+`"`) {
			t.Errorf("the dialog that adds a request lacks #%s", id)
		}
	}
	if !strings.Contains(accept, "Adding a hub shares no device with it: each device's Sharing tab does.") {
		t.Error("the dialog that adds a request does not say that linking shares nothing")
	}
	if !strings.Contains(accept, "Settings → Mesh") {
		t.Error("the dialog that adds a request does not say where to compare the ID")
	}
	for _, want := range []string{"/pending/", "/accept", "/ignore", "/api/v1/admin/mesh/links", "Waiting for {hub} to accept this hub"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if !strings.Contains(funcBody(t, js, "refreshTargets"), "if (state.owner) pollMesh();") {
		t.Error("only the owner polls the mesh for requests")
	}
	if !strings.Contains(funcBody(t, js, "pollMesh"), "MESH_SLOW_POLL") {
		t.Error("the mesh is polled as fast outside Settings as in it")
	}
	if !strings.Contains(funcBody(t, js, "meshToSave"), "out.discovery") {
		t.Error("the discovery switch is not saved")
	}
	for _, id := range []string{"mesh-requests", "mesh-links", "mesh-nearby", "mesh-hubs", "mesh-activity"} {
		if !regexp.MustCompile(`showNodes\(\$\("` + id + `"\)`).MatchString(js) {
			t.Errorf("#%s is drawn again on every poll without showNodes", id)
		}
	}
	for _, bad := range []string{"innerHTML", "insertAdjacentHTML", "outerHTML"} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js uses %s", bad)
		}
	}
}

// TestMeshAddIsConfirmed checks that adding a hub, from Nearby hubs or by
// its ID, goes through the confirmation that accepting a request has: an
// announcement anyone on the LAN can send must not link with one click.
// A nearby hub is added without the address it was heard at, a nearby
// name another hub also uses is marked, what happens next is said by
// case, and no hub can be renamed to nothing.
func TestMeshAddIsConfirmed(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := files.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	page, js := read("index.html"), read("app.js")
	nearby := funcBody(t, js, "renderNearby")
	if !strings.Contains(nearby, "openConfirmAdd(") || strings.Contains(nearby, "addHub(") || regexp.MustCompile(`openConfirmAdd\(\{[^}]*\baddress:`).MatchString(nearby) {
		t.Errorf("Nearby Add does not open the confirmation, or passes the heard address:\n%s", nearby)
	}
	if !strings.Contains(nearby, "Another hub also calls itself") {
		t.Error("a nearby name that another hub also uses is not marked")
	}
	if !strings.Contains(funcBody(t, js, "onAddHub"), "openConfirmAdd(") {
		t.Error("adding a hub by its ID does not open the confirmation")
	}
	confirmAdd := funcBody(t, js, "openConfirmAdd") + funcBody(t, js, "renderConfirmAdd")
	for _, want := range []string{`"mesh-accept-dialog"`, "groupedID("} {
		if !strings.Contains(confirmAdd, want) {
			t.Errorf("openConfirmAdd lacks %s", want)
		}
	}
	if strings.Contains(funcBody(t, js, "addHub"), "users") {
		t.Error("adding a hub still sends users")
	}
	for _, want := range []string{"will see a request to add this hub", "give it an address if it is on another network"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if strings.Contains(page, "That hub shows a request to add this one") {
		t.Error("the Add a hub dialog still promises a request")
	}
	save := funcBody(t, js, "meshToSave")
	if strings.Contains(save, `"nothing"`) || !strings.Contains(save, "A hub always has a name in the mesh") {
		t.Error("a hub can still be renamed to nothing")
	}
}

// i18nTable reads the translation table in i18n.js. The file is
// `const I18N = <JSON>;` after its leading comment lines and holds nothing
// else, so that it stays a table: the code that uses it lives in app.js.
// A key given twice is an error, since the second would hide the first.
func i18nTable(t *testing.T) map[string]map[string]string {
	t.Helper()
	data, err := files.ReadFile("static/i18n.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	for strings.HasPrefix(src, "//") {
		_, src, _ = strings.Cut(src, "\n")
	}
	body, ok := strings.CutPrefix(src, "const I18N = ")
	if !ok {
		t.Fatal("i18n.js does not start with `const I18N = ` after its comment")
	}
	body, ok = strings.CutSuffix(body, ";\n")
	if !ok {
		t.Fatal("i18n.js does not end with the table's `;`")
	}
	dec := json.NewDecoder(strings.NewReader(body))
	if err := checkJSONKeys(dec); err != nil {
		t.Fatalf("i18n.js: %v", err)
	}
	if dec.More() {
		t.Fatal("i18n.js holds more than the table")
	}
	var table map[string]map[string]string
	if err := json.Unmarshal([]byte(body), &table); err != nil {
		t.Fatalf("i18n.js is not a table of strings: %v", err)
	}
	return table
}

// checkJSONKeys reads one JSON value from dec and fails on an object with
// the same key twice.
func checkJSONKeys(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return err
			}
			key := k.(string)
			if seen[key] {
				return fmt.Errorf("key %q is given twice", key)
			}
			seen[key] = true
			if err := checkJSONKeys(dec); err != nil {
				return err
			}
		}
		_, err = dec.Token()
	case json.Delim('['):
		for dec.More() {
			if err := checkJSONKeys(dec); err != nil {
				return err
			}
		}
		_, err = dec.Token()
	}
	return err
}

// i18nSkipTags hold text that is never translated: code, keys, logs, and
// what a user typed.
var i18nSkipTags = map[string]bool{"script": true, "style": true, "code": true, "kbd": true, "pre": true, "textarea": true}

// voidTags have no end tag.
var voidTags = map[string]bool{"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true,
	"img": true, "input": true, "link": true, "meta": true, "source": true, "track": true, "wbr": true}

// pageTexts returns what translatePage in app.js would look up in
// index.html's body: every text node and title, placeholder, aria-label
// and alt value, with runs of white space made one space. The contents of
// an element marked data-i18n-skip (names, logs) are left out, but not its
// own attributes; i18nSkipTags are left out whole.
func pageTexts(t *testing.T, page string) []string {
	t.Helper()
	start := strings.Index(page, "<body")
	if start < 0 {
		t.Fatal("index.html has no <body>")
	}
	page = page[start:]
	tagRE := regexp.MustCompile(`<!--[\s\S]*?-->|<(/?)([a-zA-Z][a-zA-Z0-9-]*)((?:\s+[^\s/>="']+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>"']+))?)*)\s*(/?)>`)
	attrRE := regexp.MustCompile(`([^\s/>="']+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>"']+)))?`)
	type open struct {
		tag  string
		skip bool
	}
	var stack []open
	skipping := func() bool { return len(stack) > 0 && stack[len(stack)-1].skip }
	var out []string
	add := func(s string) {
		if s = strings.Join(strings.Fields(html.UnescapeString(s)), " "); s != "" {
			out = append(out, s)
		}
	}
	pos := 0
	for _, m := range tagRE.FindAllStringSubmatchIndex(page, -1) {
		if !skipping() {
			add(page[pos:m[0]])
		}
		pos = m[1]
		if m[4] < 0 { // a comment
			continue
		}
		tag := strings.ToLower(page[m[4]:m[5]])
		if page[m[2]:m[3]] == "/" {
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].tag == tag {
					stack = stack[:i]
					break
				}
			}
			continue
		}
		attrs := map[string]string{}
		for _, a := range attrRE.FindAllStringSubmatch(page[m[6]:m[7]], -1) {
			attrs[strings.ToLower(a[1])] = a[2] + a[3] + a[4]
		}
		_, marked := attrs["data-i18n-skip"]
		skip := skipping() || marked || i18nSkipTags[tag]
		if !skipping() && !i18nSkipTags[tag] {
			for _, name := range []string{"title", "placeholder", "aria-label", "alt"} {
				add(attrs[name])
			}
		}
		if !voidTags[tag] && page[m[8]:m[9]] != "/" {
			stack = append(stack, open{tag, skip})
		}
	}
	return out
}

// untranslated are texts in index.html that read the same in every
// language: names of products, keys and protocols, and examples of what
// is typed or what a device prints.
var untranslated = map[string]bool{
	"benchhub": true, "github.com/lyx10101010/embedded-benchhub": true, "SSH": true,
	"Esc": true, "Ctrl-C": true, "Ctrl-W": true, "Break": true,
	"router-01": true, "uart0": true, "root": true, `C:\Users\me\.ssh\id_ed25519`: true,
	"LF (\\n)": true, "CR LF (\\r\\n)": true,
	"login: $": true, "Password: $": true, "Please press Enter to activate this console": true,
	"auto": true, "esptool (Espressif ESP32, ESP8266)": true,
	"SEGGER J-Link": true, "ST-Link": true, "CMSIS-DAP / DAPLink": true,
	"interface/ftdi/esp32_devkitj_v1.cfg": true, "target/stm32f4x.cfg": true, "nRF54L10_M33": true,
	"SWD": true, "JTAG": true, "1 MHz": true, "4 MHz": true, "8 MHz": true, "12 MHz": true, "kHz": true,
	"J-Link Commander": true, "nrfutil (Nordic)": true,
	"claude-laptop": true, "lab-a": true, "host:7300": true,
	"Kermit (U-Boot loadb)": true, "YMODEM (U-Boot loady)": true, "0x0": true, "0x8000": true, "0x10000": true,
	"ABCD-EFGH-JKMN": true, "bh_…": true, "3f9c-0e12-…": true, "ID": true, "Shell": true,
	"/tmp/app": true, "/var/log/messages": true,
}

// jsToken is a token of app.js as the i18n tests see it: a string or
// template literal (kind '"' or '`', with text its value; a template's
// text is its literal parts, ${…} left out), an identifier or number
// (kind 'a'), or a punctuation character (kind its character).
// Comments and regular expressions are left out.
type jsToken struct {
	kind  byte
	text  string
	start int
}

// jsTokens splits js into tokens. It knows enough JavaScript for app.js:
// a '/' starts a regular expression where an expression may start.
func jsTokens(t *testing.T, js string) []jsToken {
	t.Helper()
	var out []jsToken
	// tmpl holds, for each template literal open around a ${…}, the brace
	// depth at which its ${ was opened.
	var tmpl []int
	depth := 0
	isWord := func(c byte) bool {
		return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	regexAllowed := func() bool {
		if len(out) == 0 {
			return true
		}
		last := out[len(out)-1]
		switch last.kind {
		case 'a':
			return last.text == "return" || last.text == "typeof" || last.text == "case"
		case '"', '`', ')', ']', '}':
			return false
		}
		return true
	}
	// template reads a template literal's text from i (after ` or }) to
	// its end or to a ${, and returns where it stopped.
	template := func(i, start int, text *strings.Builder) (int, bool) {
		for i < len(js) {
			switch {
			case js[i] == '\\':
				i += 2
			case js[i] == '`':
				return i + 1, true
			case js[i] == '$' && i+1 < len(js) && js[i+1] == '{':
				return i + 2, false
			default:
				text.WriteByte(js[i])
				i++
			}
		}
		t.Fatalf("app.js: template literal at %d does not end", start)
		return i, true
	}
	for i := 0; i < len(js); {
		c := js[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case strings.HasPrefix(js[i:], "//"):
			for i < len(js) && js[i] != '\n' {
				i++
			}
		case strings.HasPrefix(js[i:], "/*"):
			end := strings.Index(js[i+2:], "*/")
			if end < 0 {
				t.Fatal("app.js: a comment does not end")
			}
			i += end + 4
		case c == '"' || c == '\'':
			j := i + 1
			for j < len(js) && js[j] != c {
				if js[j] == '\\' {
					j++
				}
				if js[j] == '\n' {
					t.Fatalf("app.js: string at %d does not end on its line", i)
				}
				j++
			}
			lit := js[i : j+1]
			if c == '\'' {
				lit = `"` + strings.ReplaceAll(strings.ReplaceAll(lit[1:len(lit)-1], `\'`, `'`), `"`, `\"`) + `"`
			}
			v, err := strconv.Unquote(lit)
			if err != nil {
				v = lit // a JavaScript escape Go does not know; still a string
			}
			out = append(out, jsToken{'"', v, i})
			i = j + 1
		case c == '`':
			var text strings.Builder
			j, done := template(i+1, i, &text)
			out = append(out, jsToken{'`', text.String(), i})
			if !done {
				tmpl = append(tmpl, depth)
				depth++
			}
			i = j
		case c == '}' && len(tmpl) > 0 && tmpl[len(tmpl)-1] == depth-1:
			// The end of a ${…}: the template goes on, as part of the same
			// literal's text.
			depth--
			tmpl = tmpl[:len(tmpl)-1]
			var text strings.Builder
			j, done := template(i+1, i, &text)
			for k := len(out) - 1; k >= 0; k-- {
				if out[k].kind == '`' {
					// The innermost open template is the last one started
					// before this ${ whose text is still open; app.js does
					// not nest templates, so the last template token is it.
					out[k].text += text.String()
					break
				}
			}
			if !done {
				tmpl = append(tmpl, depth)
				depth++
			}
			i = j
		case c == '/' && regexAllowed():
			j, class := i+1, false
			for j < len(js) && (class || js[j] != '/') {
				switch js[j] {
				case '\\':
					j++
				case '[':
					class = true
				case ']':
					class = false
				case '\n':
					t.Fatalf("app.js: regular expression at %d does not end on its line", i)
				}
				j++
			}
			j++
			for j < len(js) && isWord(js[j]) {
				j++
			}
			i = j
		case isWord(c):
			j := i
			for j < len(js) && isWord(js[j]) {
				j++
			}
			out = append(out, jsToken{'a', js[i:j], i})
			i = j
		default:
			if c == '{' {
				depth++
			} else if c == '}' {
				depth--
			}
			out = append(out, jsToken{c, string(c), i})
			i++
		}
	}
	return out
}

// jsArgs returns the arguments of the call whose '(' is toks[open], as
// token ranges [from, to), and the index of its ')'.
func jsArgs(toks []jsToken, open int) ([][2]int, int) {
	var args [][2]int
	depth, from := 0, open+1
	for i := open; i < len(toks); i++ {
		switch toks[i].kind {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
			if depth == 0 {
				if i > from {
					args = append(args, [2]int{from, i})
				}
				return args, i
			}
		case ',':
			if depth == 1 {
				args = append(args, [2]int{from, i})
				from = i + 1
			}
		}
	}
	return args, len(toks)
}

// jsExprEnd returns where the expression starting at toks[from] ends: at a
// ';' or ',' outside brackets, or at the bracket that closes around it.
func jsExprEnd(toks []jsToken, from int) int {
	depth := 0
	for i := from; i < len(toks); i++ {
		switch toks[i].kind {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				return i
			}
			depth--
		case ';', ',':
			if depth == 0 {
				return i
			}
		}
	}
	return len(toks)
}

// i18nCalls finds app.js's calls of t() and tKey(). keys are the string
// literals in their first argument, which are the texts looked up; in
// marks the tokens of those arguments. A template literal there is an
// error, and so is an argument without a literal unless it is one of
// tVariables.
func i18nCalls(t *testing.T, js string, toks []jsToken) (keys []string, in map[int]bool) {
	t.Helper()
	in = map[int]bool{}
	for i := 0; i+1 < len(toks); i++ {
		if toks[i].kind != 'a' || toks[i].text != "t" && toks[i].text != "tKey" || toks[i+1].kind != '(' {
			continue
		}
		if i > 0 && (toks[i-1].kind == '.' || toks[i-1].kind == 'a' && toks[i-1].text == "function") {
			continue
		}
		args, _ := jsArgs(toks, i+1)
		if len(args) == 0 {
			t.Errorf("app.js calls %s() without a text", toks[i].text)
			continue
		}
		a := args[0]
		lits := 0
		for k := a[0]; k < a[1]; k++ {
			in[k] = true
			switch toks[k].kind {
			case '`':
				t.Errorf("app.js passes a template literal to %s(); use {placeholders}: `%s`", toks[i].text, toks[k].text)
			case '"':
				lits++
				keys = append(keys, toks[k].text)
			}
		}
		if lits == 0 {
			if expr := strings.TrimSpace(js[toks[a[0]].start:toks[a[1]].start]); !tVariables[expr] {
				t.Errorf("app.js passes %s to %s(): pass the text itself, or add the expression to tVariables once its values are all keys", expr, toks[i].text)
			}
		}
	}
	return keys, in
}

// tVariables are the expressions app.js may pass to t() that are not
// literals. Each holds a text that is a key: a tKey() literal, or text
// index.html shows (which TestChineseCoversThePage covers).
var tVariables = map[string]bool{
	"en":                  true, // translatePage: index.html's own text
	"s":                   true, // tKey's own parameter
	"g.down":              true, // hubGroups: tKey literals
	"SIGNED_OUT":          true,
	"NOT_WATCHABLE":       true,
	"b.dataset.title":     true, // a button's title as index.html wrote it (staticAttr)
	"PROBE_BUSY[busy]":    true,
	"LEVEL_WORDS[l]":      true,
	"why":                 true, // showAgentToken: tKey literals
	"l.label":             true, // LAYOUTS: tKey literals
	"TOOL_GROUPS[g.name]": true,
	"RISK[g.name]":        true,
	"DEFAULT_OFF_WHY[g.name] || DEFAULT_OFF_WHY.flash": true,
	"flash.dataset.title":                              true, // as b.dataset.title
	"state.probeBusy":                                  true, // tKey literals
	"state.connBusy":                                   true, // tKey literals
	"state.powerBusy":                                  true, // tKey literals
	"one":                                              true, // consoleError: tKey literals
	"several":                                          true, // consoleError: tKey literals
}

// i18nSinks are where app.js turns text into something people read: an
// assignment to one of the properties (".textContent ="), or arguments of
// a call (name → which arguments, counted from 0; -1 for all).
var (
	i18nProps    = map[string]bool{"textContent": true, "title": true, "placeholder": true, "label": true, "ariaLabel": true}
	i18nCallArgs = map[string][]int{
		"toast": {0}, "confirm": {0}, "prompt": {0}, "alert": {0},
		"formError": {1}, "deviceError": {1}, "askLogin": {0}, "askSetup": {1},
		"Option": {0}, "el": {2}, "append": {-1}, "prepend": {-1}, "createTextNode": {0},
		"probeAction": {2, 3}, "powerAction": {1, 2},
	}
	// i18nKeys are object keys whose string values are shown.
	i18nKeys = map[string]bool{"label": true, "title": true, "text": true, "hint": true}
)

// i18nShown are the strings app.js shows as they are, in every language:
// symbols, product names, protocol words, and placeholders of the forms
// "{name}" that are filled from data.
var i18nShown = map[string]bool{
	"": true, "benchhub": true, "SSH": true, "+ SSH": true, "GDB :": true, "?": true, "▾": true, "1": true,
	"ID ": true, " dBm": true,
	// commands to copy, filled with addresses, names and tokens
	`claude mcp add --transport http benchhub  --header "Authorization: Bearer "`: true, "ssh -p  @": true,
}

// TestKeyConstantsAreShownTranslated checks that a constant holding a
// tKey() text is only ever read as t(CONST): tKey leaves the text English,
// so a constant shown any other way would show English in every language.
func TestKeyConstantsAreShownTranslated(t *testing.T) {
	data, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(data)
	toks := jsTokens(t, js)
	consts := map[string]int{}
	for i := 0; i+3 < len(toks); i++ {
		if toks[i].kind == 'a' && toks[i].text == "const" && toks[i+1].kind == 'a' && toks[i+2].text == "=" && toks[i+3].text == "tKey" {
			consts[toks[i+1].text] = i + 1
		}
	}
	if len(consts) == 0 {
		t.Fatal("app.js has no tKey constants; is the test still reading it right?")
	}
	for name, decl := range consts {
		uses := 0
		for i := 2; i+1 < len(toks); i++ {
			if i == decl || toks[i].kind != 'a' || toks[i].text != name || toks[i-1].kind == '.' {
				continue
			}
			uses++
			if toks[i-2].text != "t" || toks[i-1].kind != '(' || toks[i+1].kind != ')' || toks[i-3].kind == '.' {
				t.Errorf("app.js line %d reads %s without t(): show it as t(%s)", strings.Count(js[:toks[i].start], "\n")+1, name, name)
			}
		}
		if uses == 0 {
			t.Errorf("app.js never shows %s", name)
		}
	}
}

// TestPageTextIsTranslated checks every place app.js writes text people
// read (i18nProps, i18nCallArgs, i18nKeys): a string literal there is
// either in a t() or tKey() call or on i18nShown, and a template literal
// has no words in its own text. So `x.textContent = "Some English"` fails.
// It also checks that nothing in app.js shadows t, which would turn a t()
// call into a call of something else.
func TestPageTextIsTranslated(t *testing.T) {
	data, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(data)
	toks := jsTokens(t, js)
	_, translated := i18nCalls(t, js, toks)
	words := regexp.MustCompile(`[A-Za-z]{2,}`)
	line := func(k int) int { return strings.Count(js[:toks[k].start], "\n") + 1 }
	// match pairs each opening bracket with its closing one.
	match := map[int]int{}
	var open []int
	for k, tok := range toks {
		switch tok.kind {
		case '(', '[', '{':
			open = append(open, k)
		case ')', ']', '}':
			if len(open) > 0 {
				match[open[len(open)-1]] = k
				open = open[:len(open)-1]
			}
		}
	}
	keyword := map[string]bool{"return": true, "typeof": true, "in": true, "of": true, "case": true}
	isOp := func(k int, c byte) bool { return k >= 0 && k < len(toks) && toks[k].kind == c }
	// check looks at the strings between from and to that become the
	// text: not the arguments of a call or an index inside (a call that
	// shows text is a sink of its own), nor a side of a comparison.
	check := func(from, to int, where string) {
		for k := from; k < to; k++ {
			tok := toks[k]
			if (tok.kind == '(' || tok.kind == '[') && k > from {
				prev := toks[k-1]
				if prev.kind == ')' || prev.kind == ']' || prev.kind == 'a' && !keyword[prev.text] {
					k = match[k]
					continue
				}
			}
			if translated[k] {
				continue
			}
			compared := isOp(k-1, '=') && (isOp(k-2, '=') || isOp(k-2, '!')) || isOp(k+1, '=') && isOp(k+2, '=') || isOp(k+1, '!') && isOp(k+2, '=')
			if compared {
				continue
			}
			if tok.kind == '"' && !i18nShown[tok.text] && words.MatchString(tok.text) {
				t.Errorf("app.js:%d: %s shows %q without t()", line(k), where, tok.text)
			}
			if tok.kind == '`' && !i18nShown[tok.text] && words.MatchString(tok.text) {
				t.Errorf("app.js:%d: %s shows the template `%s` without t()", line(k), where, tok.text)
			}
		}
	}
	for i := 0; i+1 < len(toks); i++ {
		tok := toks[i]
		if tok.kind != 'a' {
			continue
		}
		switch {
		case i18nProps[tok.text] && i > 0 && toks[i-1].kind == '.' && toks[i+1].kind == '=' && (i+2 >= len(toks) || toks[i+2].kind != '='):
			check(i+2, jsExprEnd(toks, i+2), "."+tok.text)
		case i18nKeys[tok.text] && toks[i+1].kind == ':' && i > 0 && (toks[i-1].kind == '{' || toks[i-1].kind == ','):
			check(i+2, jsExprEnd(toks, i+2), tok.text+":")
		case tok.text == "setAttribute" && toks[i+1].kind == '(':
			args, _ := jsArgs(toks, i+1)
			if len(args) == 2 && toks[args[0][0]].kind == '"' && (toks[args[0][0]].text == "title" || toks[args[0][0]].text == "aria-label" || toks[args[0][0]].text == "placeholder") {
				check(args[1][0], args[1][1], "setAttribute")
			}
		case i18nCallArgs[tok.text] != nil && toks[i+1].kind == '(' && !(i > 0 && toks[i-1].kind == 'a' && toks[i-1].text == "function"):
			args, _ := jsArgs(toks, i+1)
			for n, a := range args {
				for _, want := range i18nCallArgs[tok.text] {
					if want == n || want == -1 {
						check(a[0], a[1], tok.text+"()")
					}
				}
			}
		}
	}
	for _, re := range []string{`\b(?:const|let|var)\s+t\b`, `\(\s*t\s*\)\s*=>`, `[(,]\s*t\s*[,)][^;\n]*=>`, `\bt\s*=>`, `\bfunction\s*\w*\s*\(\s*(?:[^)]*,\s*)?t\s*[,)=]`, `\bfor\s*\(\s*(?:const|let|var)\s+t\s+of\b`} {
		if m := regexp.MustCompile(re).FindString(js); m != "" {
			t.Errorf("app.js shadows t, the translation function: %q", m)
		}
	}
}

// TestChineseCoversThePage checks the zh-CN table against the page: every
// text index.html shows and every literal app.js passes to t() has a
// translation, every translation is used, and each keeps the key's
// {placeholders}.
func TestChineseCoversThePage(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := files.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	page, js := read("index.html"), read("app.js")
	zh := i18nTable(t)["zh-CN"]
	if len(zh) == 0 {
		t.Fatal("i18n.js has no zh-CN table")
	}
	letter := regexp.MustCompile(`[A-Za-z]`)
	used := map[string]bool{}
	shown := map[string]bool{}
	for _, s := range pageTexts(t, page) {
		used[s] = true
		shown[s] = true
		if letter.MatchString(s) && !untranslated[s] && zh[s] == "" {
			t.Errorf("index.html shows %q, which has no zh-CN translation", s)
		}
	}
	keys, _ := i18nCalls(t, js, jsTokens(t, js))
	for _, s := range keys {
		used[s] = true
		if zh[s] == "" {
			t.Errorf("app.js translates %q, which has no zh-CN translation", s)
		}
	}
	for s := range untranslated {
		if !shown[s] {
			t.Errorf("%q is listed as untranslated, but index.html does not show it", s)
		}
	}
	placeholder := regexp.MustCompile(`\{[A-Za-z_][A-Za-z0-9_]*\}`)
	for k, v := range zh {
		if !used[k] {
			t.Errorf("zh-CN translates %q, which neither index.html shows nor app.js passes to t()", k)
		}
		if untranslated[k] {
			t.Errorf("zh-CN translates %q, which is listed as untranslated", k)
		}
		want, got := placeholder.FindAllString(k, -1), placeholder.FindAllString(v, -1)
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(want, got) {
			t.Errorf("zh-CN %q has placeholders %v, its translation %q has %v", k, want, v, got)
		}
		if strings.TrimSpace(v) != v || strings.TrimSpace(k) != k {
			t.Errorf("zh-CN %q: key and translation must not start or end with white space", k)
		}
	}
}

// TestLanguageSwitch checks how the page picks its language: i18n.js is
// loaded before app.js, the top bar offers Auto, English and Chinese,
// the choice is kept under benchhub.lang, and the page is translated
// before boot() can open the setup or sign-in dialog, and only the text
// index.html itself holds. Chinese text lives only in i18n.js; the menu
// writes 中文 as character references.
func TestLanguageSwitch(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := files.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	page, js := read("index.html"), read("app.js")
	i18n, app := strings.Index(page, `<script src="i18n.js"></script>`), strings.Index(page, `<script src="app.js"></script>`)
	if i18n < 0 || app < 0 || i18n > app {
		t.Error("index.html must load i18n.js before app.js")
	}
	for _, want := range []string{`data-lang="auto"`, `data-lang="en"`, `data-lang="zh-CN"`, `id="lang-btn"`, `id="lang-switch"`, "&#x4E2D;&#x6587;"} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html lacks %s", want)
		}
	}
	if strings.Index(page, `id="lang-btn"`) > strings.Index(page, `id="sign-out"`) || strings.Index(page, `id="lang-btn"`) < strings.Index(page, `id="theme-btn"`) {
		t.Error("the language menu is not next to the theme menu")
	}
	// The sign-in and setup dialogs cover the top bar, so each offers the
	// languages itself, kept and applied as the menu's are.
	for _, id := range []string{"login", "setup"} {
		d, _, _ := strings.Cut(page[max(0, strings.Index(page, `<dialog id="`+id+`"`)):], "</dialog>")
		if !strings.Contains(d, `class="dialog-lang"`) || !strings.Contains(d, `data-lang="en"`) || !strings.Contains(d, `data-lang="zh-CN"`) {
			t.Errorf("the %s dialog offers no choice of language", id)
		}
	}
	if !strings.Contains(js, `".dialog-lang [data-lang]"`) || !strings.Contains(js, "chooseLanguage(b.dataset.lang)") {
		t.Error("the dialogs' language buttons do not choose the language")
	}
	if !strings.Contains(funcBody(t, js, "switchLanguage"), "renderDialogMessages();") {
		t.Error("switching the language leaves the dialogs' messages in the old language")
	}
	if !strings.Contains(js, `"benchhub.lang"`) {
		t.Error("app.js does not keep the language under benchhub.lang")
	}
	setLang, boot := strings.Index(js, "\n  applyLanguage();"), strings.Index(js, "\n  boot();")
	if setLang < 0 || boot < 0 || setLang > boot {
		t.Error("app.js must apply the language before boot() shows a dialog")
	}
	if !strings.Contains(funcBody(t, js, "applyLanguage"), "document.documentElement.lang") {
		t.Error("applyLanguage does not set <html lang>")
	}
	if strings.Contains(funcBody(t, js, "applyLanguage"), "location.reload") {
		t.Error("switching the language reloads the page, losing unsaved edits")
	}
	han := regexp.MustCompile(`\p{Han}`)
	for _, name := range []string{"index.html", "app.js", "app.css", "theme.js"} {
		if han.MatchString(read(name)) {
			t.Errorf("%s holds Chinese text; it belongs in i18n.js", name)
		}
	}
	// Only the page's own text is translated: registerPage notes it once,
	// before app.js draws anything, and translatePage walks that record and
	// nothing else. A name app.js shows, such as a board called "Power",
	// is never looked up, so it cannot turn into a translation.
	if n := strings.Count(js, "registerPage();"); n != 1 || strings.Index(js, "registerPage();") > setLang {
		t.Errorf("registerPage() must run once, before the language is applied (found %d calls)", n)
	}
	tp := funcBody(t, js, "translatePage")
	for _, bad := range []string{"createTreeWalker", "querySelector", "childNodes", "document.body", "getElementsBy"} {
		if strings.Contains(tp, bad) {
			t.Errorf("translatePage looks at the live page (%s) instead of the registered static text", bad)
		}
	}
	for _, want := range []string{"staticText", "staticAttrs"} {
		if !strings.Contains(tp, want) {
			t.Errorf("translatePage does not use %s", want)
		}
	}
	if !strings.Contains(js, "function translatePage() {") {
		t.Error("translatePage takes a root: it must translate only the registered static text")
	}
	if strings.Count(js, "translatePage(") != 2 {
		t.Error("translatePage is called from more places than applyLanguage")
	}
}

// TestSignInErrorsAreThePagesOwnText checks that a refused sign-in or
// setup shows the page's own text for the server's codes, so a Chinese
// page does not answer in English, with the wait from Retry-After.
func TestSignInErrorsAreThePagesOwnText(t *testing.T) {
	data, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(data)
	auth := funcBody(t, js, "authError")
	for _, code := range []string{"bad_login", "bad_setup_code", "too_many_attempts"} {
		if !regexp.MustCompile(`case "` + code + `":\s*return \(\) => t\(`).MatchString(auth) {
			t.Errorf("authError does not give the page's own text for %s", code)
		}
	}
	if !strings.Contains(auth, "err.retryAfter") {
		t.Error("authError does not say how long to wait")
	}
	if !strings.Contains(funcBody(t, js, "api"), `err.retryAfter = Number(res.headers.get("Retry-After"))`) {
		t.Error("api() does not keep Retry-After")
	}
	for _, fn := range []string{"onLogin", "onSetup"} {
		if !strings.Contains(funcBody(t, js, fn), "authError(err)") {
			t.Errorf("%s does not show authError", fn)
		}
	}
}

// TestEscapeKeepsTheSignInDialogs checks that Escape cannot close the
// sign-in or setup dialog into an empty page.
func TestEscapeKeepsTheSignInDialogs(t *testing.T) {
	data, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`for \(const id of \["login", "setup"\]\) \{[^}]*\$\(id\)\.addEventListener\("cancel", \(e\) => e\.preventDefault\(\)\)`).MatchString(string(data)) {
		t.Error("Escape can close the sign-in or setup dialog")
	}
	if !strings.Contains(string(data), `$(id).addEventListener("close", () => {`) || regexp.MustCompile(`\$\("(login|setup)"\)\.close\(\)`).MatchString(string(data)) {
		t.Error("a close of the sign-in or setup dialog that the page did not ask for must open it again, and the page must close them with closeAuthDialog")
	}
}

// TestLoginFieldsSuggest checks that → completes the automatic login
// fields with their examples, which must stay as the board prints them.
func TestLoginFieldsSuggest(t *testing.T) {
	page := string(mustRead(t, "static/index.html"))
	js := string(mustRead(t, "static/app.js"))
	zh := i18nTable(t)["zh-CN"]
	for id, hint := range map[string]string{
		"f-luserprompt": "login: $",
		"f-luser":       "root",
		"f-lpwprompt":   "Password: $",
		"f-lwake":       "Please press Enter to activate this console",
	} {
		re := regexp.MustCompile(`<input id="` + id + `" data-suggest [^>]*placeholder="` + regexp.QuoteMeta(hint) + `"`)
		if !re.MatchString(page) {
			t.Errorf("#%s is not marked data-suggest with placeholder %q", id, hint)
		}
		if _, ok := zh[hint]; ok {
			t.Errorf("%q is translated: → would fill in the translation, which no board prints", hint)
		}
	}
	for _, want := range []string{
		`document.querySelectorAll("input[data-suggest]")`,
		`e.key !== "ArrowRight"`,
		`!hint.startsWith(v) || f.selectionStart !== v.length || f.selectionEnd !== v.length`,
		`f.dispatchEvent(new Event("input", { bubbles: true }));`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %s", want)
		}
	}
}

// The device list's hub heads fold their boards away; the browser
// remembers which, and a folded head still says what it holds.
func TestSidebarFoldsHubGroups(t *testing.T) {
	js := string(mustRead(t, "static/app.js"))
	css := string(mustRead(t, "static/app.css"))
	list := funcBody(t, js, "renderDeviceList")
	for _, want := range []string{"foldedHubs()", "folded.has(g.hub) ? [sideGroupHead(g, true)]", "[sideGroupHead(g, false), ...g.boards.map("} {
		if !strings.Contains(list, want) {
			t.Errorf("renderDeviceList lacks %s", want)
		}
	}
	if !strings.Contains(funcBody(t, js, "foldedHubs"), `recall("benchhub.side.collapsed")`) {
		t.Error("foldedHubs does not read what this browser remembers")
	}
	head := funcBody(t, js, "sideGroupHead")
	for _, want := range []string{
		`el("button", head.className + (folded ? " collapsed" : "")`,
		`b.type = "button";`,
		`b.setAttribute("aria-expanded", String(!folded));`,
		`el("span", "count", String(g.boards.length))`,
		`tg.name === state.current`,
		`remember("benchhub.side.collapsed",`,
		`?.focus();`,
	} {
		if !strings.Contains(head, want) {
			t.Errorf("sideGroupHead lacks %s", want)
		}
	}
	zh := i18nTable(t)["zh-CN"]
	for _, s := range []string{"Hide this hub's devices", "Show this hub's devices"} {
		if !strings.Contains(head, `t("`+s+`")`) || zh[s] == "" {
			t.Errorf("%q is not used or not translated", s)
		}
	}
	for _, want := range []string{"button.dev-group {", ".dev-group.collapsed .fold { transform: rotate(-90deg); }", ".dev-group.current {"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lacks %s", want)
		}
	}
}

// TestProbeCoresEditor checks that the device editor edits a J-Link's
// other cores and sends them with the probe, so saving a device keeps them.
func TestProbeCoresEditor(t *testing.T) {
	data, err := files.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	editor := pageSection(t, string(data), "devices")
	start := strings.Index(editor, `id="d-probe"`)
	if start < 0 {
		t.Fatal("the device editor has no probe panel")
	}
	probe := editor[start:]
	if end := strings.Index(probe, `<section class="d-panel"`); end >= 0 {
		probe = probe[:end]
	}
	for _, id := range []string{"f-cores", "f-cores-rows", "f-core-add", "core-devices"} {
		if !strings.Contains(probe, `id="`+id+`"`) {
			t.Errorf("the probe panel lacks #%s", id)
		}
	}
	list := regexp.MustCompile(`(?s)<datalist id="core-devices">(.*?)</datalist>`).FindStringSubmatch(probe)
	if list == nil {
		t.Fatal("no core-devices datalist")
	}
	opts := regexp.MustCompile(`<option value="([^"]+)"`).FindAllStringSubmatch(list[1], -1)
	if len(opts) != 1 || opts[0][1] != "nRF5340_xxAA_NET" {
		t.Errorf("core-devices lists %v, want only nRF5340_xxAA_NET", opts)
	}
	js, err := files.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(js)
	i := strings.Index(s, `driver: "jlink",`)
	if i < 0 {
		t.Fatal("app.js builds no J-Link probe body")
	}
	body := s[i : i+strings.Index(s[i:], "};")]
	if !strings.Contains(body, "cores:") {
		t.Error("the J-Link probe body sent on save has no cores")
	}
}

// TestProbeCoreSwitcher checks that the probe panel switches between a
// probe's cores, and that every probe call goes to the chosen core.
func TestProbeCoreSwitcher(t *testing.T) {
	page := string(mustRead(t, "static/index.html"))
	box := page[strings.Index(page, `id="probe-box"`):]
	box = box[:strings.Index(box, `id="power-box"`)]
	if !strings.Contains(box, `id="probe-cores"`) {
		t.Error("#probe-box has no #probe-cores")
	}
	js := string(mustRead(t, "static/app.js"))
	start := strings.Index(js, "function probePath(tg, rest")
	if start < 0 {
		t.Fatal("app.js has no probePath(tg, rest, …)")
	}
	body := js[start : start+strings.Index(js[start:], "\n  }\n")]
	if !strings.Contains(body, `"/cores/" + encodeURIComponent(core)`) {
		t.Errorf("probePath does not add the core:\n%s", body)
	}
	if n, in := strings.Count(js, "/probe"), strings.Count(body, "/probe"); n != in {
		t.Errorf("app.js names a probe path %d times outside probePath", n-in)
	}
	zh := i18nTable(t)["zh-CN"]
	for _, key := range []string{
		"Erase core {core} of {name}? Its firmware will be gone until you flash it again. A read-back protected core is recovered, and recovering the nRF5340's network core erases the application core too.",
		"Erase the whole chip of {name}? The firmware will be gone until you flash it again. On the nRF5340 this erases the network core too.",
		"Flash {file} to core {core} of {name}? The main core restarts with it.",
		"Standby",
	} {
		if _, ok := zh[key]; !ok {
			t.Errorf("i18n.js has no zh-CN for %q", key)
		}
	}
}

// TestDeviceListCopiesNames checks that each device in the device list
// has a button that copies its name, the one agents use (hub/board for a
// board of another hub): beside the device's own button, since buttons do
// not nest and a click on it must not switch devices, shown on hover or
// focus, and always on a touch screen, which has no hover.
func TestDeviceListCopiesNames(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := files.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	js, css := read("app.js"), read("app.css")
	list := funcBody(t, js, "renderDeviceList")
	if strings.Contains(list, "deviceButton(") || strings.Count(list, "deviceItem(tg)") != 2 {
		t.Error("renderDeviceList does not draw every device with deviceItem")
	}
	item := funcBody(t, js, "deviceItem")
	for _, want := range []string{`"device-item"`, "deviceButton(tg)", "device-copy", "writeClipboard(tg.name)", `t("Copy the name {name}", { name: tg.name })`} {
		if !strings.Contains(item, want) {
			t.Errorf("deviceItem lacks %q", want)
		}
	}
	if strings.Contains(funcBody(t, js, "deviceButton"), "device-copy") {
		t.Error("the copy button is inside the device's button")
	}
	for _, want := range []string{".device-item:hover .device-copy", ".device-item:focus-within .device-copy", "@media (hover: none)"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lacks %q", want)
		}
	}
}

// TestBoardNotes checks that a board's notes are edited on the General tab
// and shown from the console's header, there only for a board that has
// some, and as plain text: another hub's owner wrote those of its boards.
func TestBoardNotes(t *testing.T) {
	page, js := string(mustRead(t, "static/index.html")), string(mustRead(t, "static/app.js"))
	general := regexp.MustCompile(`(?s)<section class="d-panel" id="d-general".*?</section>`).FindString(page)
	if !regexp.MustCompile(`<textarea id="f-notes"[^>]*maxlength="2000"`).MatchString(general) {
		t.Error("the General tab has no notes field limited to 2000 characters")
	}
	if !strings.Contains(general, "no passwords") {
		t.Error("the notes field does not warn about passwords")
	}
	bar := page[strings.Index(page, `id="device-bar"`):]
	bar = bar[:strings.Index(bar, "</header>")]
	if !regexp.MustCompile(`<button id="show-notes"[^>]*hidden`).MatchString(bar) {
		t.Error("the console's header has no notes button that starts hidden")
	}
	for _, id := range []string{"notes-dialog", "notes-text", "notes-title"} {
		if !strings.Contains(page, `id="`+id+`"`) {
			t.Errorf("index.html has no #%s", id)
		}
	}
	if got := funcBody(t, js, "renderHeader"); !strings.Contains(got, `$("show-notes").hidden = !has || !tg.has_notes`) {
		t.Error("renderHeader does not show the notes button only for a board with notes")
	}
	show := funcBody(t, js, "showNotes")
	if !strings.Contains(show, `/notes`) || !strings.Contains(show, `$("notes-text").textContent = `) || strings.Contains(show, "innerHTML") {
		t.Errorf("showNotes does not show the notes as plain text:\n%s", show)
	}
	if !strings.Contains(js, `$("f-notes").value = cfg.notes || ""`) || !strings.Contains(funcBody(t, js, "onSaveDevice"), `notes: $("f-notes").value`) {
		t.Error("the device editor does not load and save the notes")
	}
}

// The owner reads on every page that benchhub cannot write to its own
// folder, and what that loses, in every language; a folder's name and the
// system's words are shown as plain text.
func TestUnwritableFolderBar(t *testing.T) {
	page, js := string(mustRead(t, "static/index.html")), string(mustRead(t, "static/app.js"))
	head := strings.Index(page, "</header>")
	bar := strings.Index(page, `<div id="health-bar" class="health-bar" role="alert" hidden>`)
	first := strings.Index(page, `<section class="page"`)
	if head < 0 || bar < head || first < bar {
		t.Error("the health bar is not hidden between the top bar and the first page")
	}
	load := funcBody(t, js, "loadHealth")
	if !strings.Contains(load, "if (!state.owner) return;") || !strings.Contains(load, `"/api/v1/admin/health"`) {
		t.Errorf("loadHealth does not ask as the owner only:\n%s", load)
	}
	render := funcBody(t, js, "renderHealth")
	if strings.Contains(render, "innerHTML") || !strings.Contains(render, "f.path") || !strings.Contains(render, "f.error") {
		t.Errorf("renderHealth does not show the folder and the error as text:\n%s", render)
	}
	if !strings.Contains(funcBody(t, js, "switchLanguage"), "renderHealth()") {
		t.Error("switching the language does not draw the health bar again")
	}
	if !strings.Contains(js, `if (err.code === "folder_not_writable") loadHealth();`) {
		t.Error("a failed save does not show the health bar at once")
	}
	for _, l := range []string{"settings", "logs", "uploads"} {
		if !strings.Contains(js, "\n    "+l+": () => t(") {
			t.Errorf("app.js does not name what is lost with %q", l)
		}
	}
}

// A crash marks its board until the board's console was on screen, and the
// board's output is shown as text wherever it is.
func TestCrashedBoardsAreMarked(t *testing.T) {
	js, css := string(mustRead(t, "static/app.js")), string(mustRead(t, "static/app.css"))
	note := funcBody(t, js, "noteCrashes")
	if !strings.Contains(note, `state.page === "console" && tg.name === state.current && !document.hidden`) {
		t.Errorf("a crash counts as seen without its console on screen:\n%s", note)
	}
	// before is only there for a board that was listed already: a page that
	// was just opened, or a hub that came back, tells of no old crash.
	if !strings.Contains(note, "before && before.time !== time") {
		t.Errorf("old crashes are announced as new ones:\n%s", note)
	}
	for _, f := range []string{"refreshTargets", "select"} {
		body := funcBody(t, js, f)
		if n, r := strings.Index(body, "noteCrashes();"), strings.LastIndex(body, "renderDeviceList();"); n < 0 || r < n {
			t.Errorf("%s does not note crashes before it draws the list", f)
		}
	}
	for _, f := range []string{"deviceButton", "sideGroupHead"} {
		if !strings.Contains(funcBody(t, js, f), "crashMark(") {
			t.Errorf("%s shows no mark", f)
		}
	}
	if strings.Contains(funcBody(t, js, "crashMark"), "innerHTML") {
		t.Error("crashMark puts a board's output into the page as HTML")
	}
	for _, sel := range []string{".crash-mark {", ".timeline li.crash {"} {
		if !strings.Contains(css, sel) {
			t.Errorf("app.css has no %s", sel)
		}
	}
}

// TestTerminalSizeAndSymbols checks that a pane tells the hub how large it
// is, at the right moments, that it takes on the size the hub tells while a
// program has the whole screen, and that it can show the symbols of a shell
// prompt.
func TestTerminalSizeAndSymbols(t *testing.T) {
	js, css := string(mustRead(t, "static/app.js")), string(mustRead(t, "static/app.css"))
	pane := funcBody(t, js, "makePane")
	for _, want := range []string{
		`if (p.own && p.live && !p.replaying && !document.hidden) p.send({ type: "size", cols: p.own.cols, rows: p.own.rows });`,
		"sizing = setTimeout(p.tellSize, 100);",
		`if (asked && !p.replaying && holdsConsole(p.console)) p.send({ type: "input", data });`,
		"const theirs = p.size?.full && !p.asked && !sameSize(p.size, own) ? p.size : null;",
		"term.write(\"\", () => {\n            if (p.ws !== ws) return;\n            p.size = m.cols ?",
		"p.replaying = false;\n            p.tellSize();",
		"fontFamily: termFont,",
	} {
		if !strings.Contains(pane, want) {
			t.Errorf("makePane lacks %q", want)
		}
	}
	// The hub drops the same replies of a terminal as the page does.
	ws, err := os.ReadFile("../api/ws.go")
	if err != nil {
		t.Fatal(err)
	}
	inGo := regexp.MustCompile("terminalReport = regexp.MustCompile\\(`(.*)`\\)").FindSubmatch(ws)
	inJS := regexp.MustCompile(`const REPORT = /(.*)/;`).FindStringSubmatch(js)
	if inGo == nil || inJS == nil || string(inGo[1]) != inJS[1] {
		t.Errorf("REPORT in app.js is not terminalReport in ws.go: %q %q", inGo, inJS)
	}

	if !strings.Contains(css, `url("vendor/symbols.woff2")`) || !strings.Contains(js, `"benchhub symbols", monospace`) {
		t.Error("the terminal does not use the font with the symbols")
	}
	if !strings.Contains(string(mustRead(t, "static/vendor/LICENSE.symbols")), "Ryan L McIntyre") {
		t.Error("the font's license is not embedded")
	}
	srv := httptest.NewServer(Handler())
	defer srv.Close()
	for file, want := range map[string]string{"vendor/symbols.woff2": "max-age=604800", "app.js": "no-cache"} {
		resp, err := http.Get(srv.URL + "/" + file)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != want {
			t.Errorf("%s: %s, Cache-Control %q", file, resp.Status, resp.Header.Get("Cache-Control"))
		}
	}
}

// TestFullScreen checks the full-screen button: it hides everything but the
// consoles, can always be left again, and is left when the consoles are.
func TestFullScreen(t *testing.T) {
	js, css, html := string(mustRead(t, "static/app.js")), string(mustRead(t, "static/app.css")), string(mustRead(t, "static/index.html"))
	for _, id := range []string{"full-btn", "full-exit"} {
		if !strings.Contains(html, `<button id="`+id+`" type="button"`) {
			t.Errorf("index.html lacks the button %s", id)
		}
	}
	// The way out must not be inside something that full screen hides.
	panes := html[strings.Index(html, `<section id="panes"`):]
	if !strings.Contains(panes[:strings.Index(panes, "</section>")], `id="full-exit"`) {
		t.Error("the button that leaves full screen is not among the consoles")
	}
	if !strings.Contains(css, "body.full :is(.topbar, .health-bar, .device-bar, .sidebar, .side-resizer, .scrim, .activity) { display: none !important; }") {
		t.Error("full screen does not hide the bars")
	}
	full := funcBody(t, js, "setFull")
	for _, want := range []string{
		"if (browserFull.matches) return;", // F11 keeps Esc for the terminal
		"requestFullscreen(",
		`navigator.keyboard.lock(["Escape"])`,
		"document.exitFullscreen()",
	} {
		if !strings.Contains(full, want) {
			t.Errorf("setFull lacks %q", want)
		}
	}
	if !strings.Contains(funcBody(t, js, "showPage"), "if (name === \"console\") fitSoon();\n    else setFull(false);") {
		t.Error("another page would open without its tabs")
	}
}
