package target

import (
	"context"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"
)

// loginTarget is a target whose console logs in automatically. feed prints
// as the board; typed returns what benchhub typed so far.
func loginTarget(t *testing.T, l Login) (tg *Target, feed func(string), typed func() string) {
	t.Helper()
	tg, port, pw := newTarget(t)
	tg.consoles["uart0"].Login = &l
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go tg.RunLogin(ctx)
	// The watcher only looks at output that arrives after it started.
	time.Sleep(20 * time.Millisecond)
	feed = func(s string) {
		if _, err := io.WriteString(pw, s); err != nil {
			t.Fatal(err)
		}
	}
	return tg, feed, port.written
}

func waitTyped(t *testing.T, typed func() string, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for typed() != want {
		if time.Now().After(deadline) {
			t.Fatalf("typed %q, want %q", typed(), want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func stays(t *testing.T, typed func() string, want string) {
	t.Helper()
	time.Sleep(80 * time.Millisecond)
	if got := typed(); got != want {
		t.Fatalf("typed %q, want it to stay %q", got, want)
	}
}

var gettyLogin = Login{
	WakePrompt:     regexp.MustCompile(`Please press Enter to activate this console`),
	UserPrompt:     regexp.MustCompile(`login: $`),
	User:           "root",
	PasswordPrompt: regexp.MustCompile(`Password: $`),
	Password:       "s3cret",
}

func TestLoginAnswersThePrompts(t *testing.T) {
	tg, feed, typed := loginTarget(t, gettyLogin)
	feed("[    9.1] random: crng init done\r\nPlease press Enter to activate this console.\r\n")
	waitTyped(t, typed, "\r")
	// The prompt arrives in pieces and in colour, as on a real line.
	feed("\r\nOpenWrt lo")
	stays(t, typed, "\r")
	feed("gin: ")
	waitTyped(t, typed, "\rroot\r")
	feed("root\r\n\x1b[0mPassword: ")
	waitTyped(t, typed, "\rroot\rs3cret\r")
	feed("\r\nBusyBox v1.33\r\nroot@OpenWrt:~# ")
	stays(t, typed, "\rroot\rs3cret\r")

	evs, _ := tg.Events().Since(0)
	var log []string
	for _, e := range evs {
		if e.Kind == "login" {
			log = append(log, e.Detail)
		}
	}
	all := strings.Join(log, " | ")
	if !strings.Contains(all, "user name root") || !strings.Contains(all, "password") {
		t.Fatalf("timeline: %s", all)
	}
	// The password itself is nowhere in the timeline.
	if strings.Contains(all, "s3cret") {
		t.Fatalf("the password is in the timeline: %s", all)
	}
	if st := tg.Status(); !st.Consoles[0].AutoLogin {
		t.Fatal("the console's status does not say it logs in by itself")
	}
}

// An empty password is a password: the answer is just Enter.
func TestLoginWithAnEmptyPassword(t *testing.T) {
	l := gettyLogin
	l.Password = ""
	_, feed, typed := loginTarget(t, l)
	feed("OpenWrt login: ")
	waitTyped(t, typed, "root\r")
	feed("root\r\nPassword: ")
	waitTyped(t, typed, "root\r\r")
}

// "Password: " is also what su, sudo and passwd print. The saved password
// answers only the login that benchhub itself started.
func TestLoginDoesNotAnswerOtherPasswordPrompts(t *testing.T) {
	_, feed, typed := loginTarget(t, gettyLogin)
	feed("root@OpenWrt:~# su admin\r\nPassword: ")
	stays(t, typed, "")
	// Without a user name prompt configured, the password prompt is the
	// login.
	l := gettyLogin
	l.UserPrompt, l.User = nil, ""
	_, feed, typed = loginTarget(t, l)
	feed("Password: ")
	waitTyped(t, typed, "s3cret\r")
}

// A wrong password makes the board ask again, forever. benchhub must not
// hammer the board, or lock the account.
func TestLoginGivesUpWhenTheBoardKeepsAsking(t *testing.T) {
	tg, feed, typed := loginTarget(t, gettyLogin)
	want := ""
	for i := 0; i < loginTries; i++ {
		feed("\r\nLogin incorrect\r\nOpenWrt login: ")
		want += "root\r"
		waitTyped(t, typed, want)
		feed("root\r\nPassword: ")
		want += "s3cret\r"
		waitTyped(t, typed, want)
	}
	feed("\r\nLogin incorrect\r\nOpenWrt login: ")
	stays(t, typed, want)
	evs, _ := tg.Events().Since(0)
	found := false
	for _, e := range evs {
		if e.Kind == "login" && strings.Contains(e.Detail, "stopped") {
			found = true
		}
	}
	if !found {
		t.Fatal("the timeline does not say that the automatic login stopped")
	}
}

func TestLoginStaysOutOfAFileTransfer(t *testing.T) {
	tg, feed, typed := loginTarget(t, gettyLogin)
	spec := tg.consoles["uart0"]
	tg.mu.Lock()
	spec.transfer = &TransferStatus{Name: "f"}
	tg.mu.Unlock()
	feed("OpenWrt login: ")
	stays(t, typed, "")
}

func TestLoginIgnoresWhatWasOnScreenBefore(t *testing.T) {
	// A prompt from before benchhub connected may be stale: the console
	// could be in a shell by now.
	tg, port, pw := newTarget(t)
	go func() { _, _ = io.WriteString(pw, "OpenWrt login: ") }()
	deadline := time.Now().Add(time.Second)
	for {
		if _, end := tg.consoles["uart0"].Console.Ring().Bounds(); end > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	l := gettyLogin
	tg.consoles["uart0"].Login = &l
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tg.RunLogin(ctx)
	stays(t, port.written, "")
}
