package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"mysqltop/internal/db"
	"mysqltop/internal/proc"
)

func TestClean(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"plain text is untouched", "SELECT 'héllo ✓ 日本'\n\tFROM t", "SELECT 'héllo ✓ 日本'\n\tFROM t"},
		{"escape", "a\x1b[2Jb", "a�[2Jb"},
		{"device control string", "a\x1bPq\x1b\\b", "a�Pq�\\b"},
		{"c1 control", "a\u009bb", "a�b"},
		{"invalid byte", "a\x9bb", "a�b"},
		{"bell, nul and delete", "a\x07b\x00c\x7f", "a�b�c�"},
		{"windows line ending", "a\r\nb", "a\nb"},
		{"carriage return", "visible\rhidden", "visiblehidden"},
	}
	for _, c := range cases {
		if got := clean(c.in); got != c.want {
			t.Errorf("%s: clean(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestCleanLine(t *testing.T) {
	cases := []struct{ in, want string }{
		{"app", "app"},
		{"a\tb\nc\rd", "a b c d"},
		{"a\x1b]0;x\x07b", "a�]0;x�b"},
	}
	for _, c := range cases {
		if got := cleanLine(c.in); got != c.want {
			t.Errorf("cleanLine(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

var colourSequence = regexp.MustCompile(`\x1b\[[0-9;:]*m`)

// terminalControls lists everything in a screen that could drive a terminal:
// anything other than printable text, line breaks and colour sequences.
func terminalControls(screen string) []string {
	var found []string
	rest := colourSequence.ReplaceAllString(screen, "")
	for i := 0; i < len(rest); {
		r, size := utf8.DecodeRuneInString(rest[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			found = append(found, fmt.Sprintf("invalid byte %q", rest[i:i+1]))
		case r != '\n' && unicode.IsControl(r):
			found = append(found, fmt.Sprintf("%q", r))
		}
		i += size
	}
	return found
}

// hostilePayloads are byte sequences another database user could put into a
// statement, a name or an error message to attack the terminal of whoever is
// watching.
var hostilePayloads = []struct{ name, bytes string }{
	{"window title", "\x1b]0;owned\x07"},
	{"clear screen", "\x1b[2J\x1b[H"},
	{"device control string", "\x1bPzz\x1b\\"},
	{"application program command", "\x1b_zz\x1b\\"},
	{"c1 control", "\u009b2J"},
	{"c1 control as a raw byte", "\x9b2J"},
	{"bell and backspace", "\x07\x08\x08"},
	{"carriage return", "\rSELECT 1"},
	{"nul", "\x00"},
}

func hostileSource(p string) *fakeSource {
	src := newFake()
	src.hostname = "host" + p
	src.versionRaw = "8.0.36" + p
	src.values["Com_select"+p] = 5
	src.threads = []proc.Thread{
		{ID: 1, User: "u" + p, Host: "h" + p, DB: "d" + p, Command: "Query" + p, State: "s" + p, Time: 5, Info: "SELECT '" + p + "' FROM t"},
		{ID: 2, User: "app", Host: "web-1", Command: "Query", State: "state" + p, Time: 4},
	}
	src.replica = &db.ReplicaStatus{IORunning: "Yes" + p, SQLRunning: "No" + p, SourceHost: "source" + p, LastError: "failed on '" + p + "'"}
	src.fullQuery = "SELECT '" + p + "'\nFROM t -- " + p + "\nWHERE `c" + p + "` = 1 /* " + p + " */"
	src.plan = &db.Table{Columns: []string{"id", "table" + p}, Rows: [][]string{{"1", "t" + p}}}
	return src
}

func TestServerTextCannotDriveTheTerminal(t *testing.T) {
	for _, payload := range hostilePayloads {
		p := payload.bytes
		check := func(screen string, m Model) {
			t.Helper()
			if found := terminalControls(m.View().Content); len(found) > 0 {
				t.Errorf("%s: %s screen contains %v", payload.name, screen, found)
			}
		}

		src := hostileSource(p)
		m := loaded(src)
		check("thread list", m)
		m = typeKeys(m, "enter")
		check("statement", m)
		m = typeKeys(m, "e")
		check("plan", m)
		if len(src.explained) != 1 || src.explained[0] != src.fullQuery {
			t.Errorf("%s: the statement must reach EXPLAIN unchanged, got %q", payload.name, src.explained)
		}

		src = hostileSource(p)
		src.explainErr = errors.New("syntax error near '" + p + "'")
		check("explain error", typeKeys(loaded(src), "e"))

		src = hostileSource(p)
		src.killErr = errors.New("cannot kill '" + p + "'")
		check("kill error", typeKeys(loaded(src), "k", "y"))

		src = hostileSource(p)
		m = loaded(src)
		src.statusErr = errors.New("lost connection to '" + p + "'")
		check("refresh error", typeKeys(m, "r"))

		check("command summary", typeKeys(loaded(hostileSource(p)), "c"))

		report, err := Snapshot(context.Background(), hostileSource(p), Options{Delay: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if found := terminalControls(report); len(found) > 0 {
			t.Errorf("%s: batch report contains %v", payload.name, found)
		}
	}
}

// TestControlBytesNeverReachTheTerminal runs the real program and looks at
// the bytes it writes. These are the sequences the renderer was found to pass
// through unchanged.
func TestControlBytesNeverReachTheTerminal(t *testing.T) {
	payload := "\x1bPzz\x1b\\\x1b_zz\x1b\\\u009b2J\u009d0;zz\u009c"
	for _, openDetail := range []bool{false, true} {
		var out bytes.Buffer
		program := tea.NewProgram(New(hostileSource(payload), Options{Delay: time.Second}),
			tea.WithInput(nil), tea.WithOutput(&out), tea.WithWindowSize(120, 40), tea.WithoutSignals())
		go func() {
			time.Sleep(300 * time.Millisecond)
			if openDetail {
				program.Send(key("e"))
				time.Sleep(300 * time.Millisecond)
			}
			program.Quit()
		}()
		if _, err := program.Run(); err != nil {
			t.Fatal(err)
		}
		written := out.String()
		for _, bad := range []string{"\x1bPzz", "\x1b_zz", "\u009b", "\u009d", "\u009c"} {
			if strings.Contains(written, bad) {
				t.Errorf("detail=%v: the program wrote %q to the terminal", openDetail, bad)
			}
		}
	}
}
