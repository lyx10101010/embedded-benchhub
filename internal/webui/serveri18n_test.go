package webui

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// serverTable is server-i18n.js: per language, what each error code
// means and the translation of each server message.
type serverTable map[string]struct {
	Codes    map[string]string `json:"codes"`
	Messages map[string]string `json:"messages"`
}

func readServerTable(t *testing.T) serverTable {
	t.Helper()
	data, err := files.ReadFile("static/server-i18n.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	for strings.HasPrefix(src, "//") {
		_, src, _ = strings.Cut(src, "\n")
	}
	body, ok := strings.CutPrefix(src, "const I18N_SERVER = ")
	if !ok {
		t.Fatal("server-i18n.js does not start with `const I18N_SERVER = ` after its comment")
	}
	body, ok = strings.CutSuffix(body, ";\n")
	if !ok {
		t.Fatal("server-i18n.js does not end with the table's `;`")
	}
	dec := json.NewDecoder(strings.NewReader(body))
	if err := checkJSONKeys(dec); err != nil {
		t.Fatalf("server-i18n.js: %v", err)
	}
	var table serverTable
	if err := json.Unmarshal([]byte(body), &table); err != nil {
		t.Fatalf("server-i18n.js is not a table: %v", err)
	}
	return table
}

// serverSource is the server's Go code, without tests.
func serverSource(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		b.Write(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// patternVerbs are the format verbs app.js's serverPatterns turns into
// groups; TestServerPatternsKnowTheirVerbs keeps the two in step.
const patternVerbs = "sqdvwxtc"

var (
	goVerb      = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z]`)
	placeholder = regexp.MustCompile(`\{(\d+)\}`)
)

// Every translated message is one the server still writes, and fills in
// each of its values once; every code is one the server still sends. A
// message changed in the Go code must be translated again, or it would
// silently show in English.
func TestServerMessagesAreTheServers(t *testing.T) {
	table := readServerTable(t)
	src := serverSource(t)
	zh, ok := table["zh-CN"]
	if !ok || len(zh.Messages) == 0 || len(zh.Codes) == 0 {
		t.Fatal("server-i18n.js has no Chinese messages or codes")
	}
	for en, tr := range zh.Messages {
		if !strings.Contains(src, strconv.Quote(en)) && !strings.Contains(src, "`"+en+"`") {
			t.Errorf("server-i18n.js translates %q, which the server no longer writes", en)
		}
		found := goVerb.FindAllString(strings.ReplaceAll(en, "%%", ""), -1)
		for _, v := range found {
			if !strings.ContainsRune(patternVerbs, rune(v[len(v)-1])) {
				t.Errorf("%q: app.js's serverPatterns does not know the verb %s, so the template never matches", en, v)
			}
		}
		verbs := len(found)
		seen := map[int]bool{}
		for _, m := range placeholder.FindAllStringSubmatch(tr, -1) {
			n, _ := strconv.Atoi(m[1])
			if n < 1 || n > verbs || seen[n] {
				t.Errorf("%q: the translation's {%d} is not one of its %d values, or is there twice", en, n, verbs)
			}
			seen[n] = true
		}
		if len(seen) != verbs {
			t.Errorf("%q: the translation fills in %d of its %d values", en, len(seen), verbs)
		}
	}
	for code := range zh.Codes {
		if !strings.Contains(src, strconv.Quote(code)) {
			t.Errorf("server-i18n.js explains the code %q, which the server no longer sends", code)
		}
	}
}

// The verbs the test above accepts are the ones app.js handles.
func TestServerPatternsKnowTheirVerbs(t *testing.T) {
	js := string(mustRead(t, "static/app.js"))
	want := "%[-+# 0-9.]*[" + patternVerbs + "]"
	if n := strings.Count(js, want); n != 2 {
		t.Errorf("app.js matches the verbs with %s %d times, want 2 (the test and the split in serverPatterns)", want, n)
	}
	for _, guard := range []string{"msg.length > serverPatternMax", "const serverPatternMax = 2048;", `"([0-9a-fA-F]+)"`} {
		if !strings.Contains(js, guard) {
			t.Errorf("app.js lacks %s", guard)
		}
	}
}

// app.js translates the server's errors where it shows them: the REST
// errors in api(), a stream's errors, and a link's and the updater's.
func TestServerErrorsAreTranslatedWhereShown(t *testing.T) {
	js := string(mustRead(t, "static/app.js"))
	for _, want := range []string{
		`new Error(tServer((data && data.error) || res.statusText, data && data.code))`,
		`showBanner(tServer(m.error, m.code)`,
		`tServer(l.error)`,
		`tServer(u.error)`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %s", want)
		}
	}
	page := string(mustRead(t, "static/index.html"))
	if i, j := strings.Index(page, `src="server-i18n.js"`), strings.Index(page, `src="app.js"`); i < 0 || i > j {
		t.Error("index.html does not load server-i18n.js before app.js")
	}
}

func mustRead(t *testing.T, name string) []byte {
	t.Helper()
	data, err := files.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
