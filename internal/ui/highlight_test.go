package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func kinds(sql string) []string {
	var out []string
	for _, tok := range tokenize(sql) {
		if strings.TrimSpace(tok.text) == "" {
			continue
		}
		out = append(out, tok.kind.String()+":"+tok.text)
	}
	return out
}

func TestTokenize(t *testing.T) {
	cases := []struct {
		sql  string
		want []string
	}{
		{
			"select p.code, sum(dh.units) as volume from `demand histories` dh",
			[]string{
				"keyword:select", "plain:p", "plain:.", "plain:code", "plain:,",
				"function:sum", "plain:(", "plain:dh", "plain:.", "plain:units", "plain:)",
				"keyword:as", "plain:volume", "keyword:from", "identifier:`demand histories`", "plain:dh",
			},
		},
		{
			"WHERE a = 'it''s' AND b = \"x\\\"y\" OR c IN (1, 2.5, 0x1F)",
			[]string{
				"keyword:WHERE", "plain:a", "plain:=", "string:'it''s'", "keyword:AND", "plain:b", "plain:=",
				"string:\"x\\\"y\"", "keyword:OR", "plain:c", "keyword:IN", "plain:(",
				"number:1", "plain:,", "number:2.5", "plain:,", "number:0x1F", "plain:)",
			},
		},
		{
			"/* app:web */ SELECT 1 -- trailing\n# hash\nFROM t",
			[]string{
				"comment:/* app:web */", "keyword:SELECT", "number:1", "comment:-- trailing",
				"comment:# hash", "keyword:FROM", "plain:t",
			},
		},
		{
			// Statements cut off by the server end mid-token.
			"SELECT 'unterminated",
			[]string{"keyword:SELECT", "string:'unterminated"},
		},
		{
			"SELECT /* unterminated",
			[]string{"keyword:SELECT", "comment:/* unterminated"},
		},
		{
			// Digits inside a name are part of the name; a minus is not a comment.
			"SELECT col1, t2.x - 1, @@version, a--b",
			[]string{
				"keyword:SELECT", "plain:col1", "plain:,", "plain:t2", "plain:.", "plain:x", "plain:-", "number:1",
				"plain:,", "plain:@@version", "plain:,", "plain:a", "plain:-", "plain:-", "plain:b",
			},
		},
		{
			// A keyword followed by a parenthesis is still a keyword.
			"INSERT INTO t VALUES (1) ON DUPLICATE KEY UPDATE n = IF(n, n, 0)",
			[]string{
				"keyword:INSERT", "keyword:INTO", "plain:t", "keyword:VALUES", "plain:(", "number:1", "plain:)",
				"keyword:ON", "keyword:DUPLICATE", "keyword:KEY", "keyword:UPDATE", "plain:n", "plain:=",
				"keyword:IF", "plain:(", "plain:n", "plain:,", "plain:n", "plain:,", "number:0", "plain:)",
			},
		},
	}
	for _, c := range cases {
		got := kinds(c.sql)
		if strings.Join(got, " | ") != strings.Join(c.want, " | ") {
			t.Errorf("tokenize(%q)\n got: %s\nwant: %s", c.sql, strings.Join(got, " | "), strings.Join(c.want, " | "))
		}
	}
}

var highlightSamples = []string{
	"",
	"SELECT 1",
	"select p.code,\n       sum(dh.units * s.cost) as cost  -- total\nfrom demand_histories dh\n\n  join stocks s on dh.stock_id = s.id",
	"SELECT 'multi\nline string' FROM t /* multi\nline comment */ WHERE x = 1",
	"SELECT 'unterminated\nstring",
	"UPDATE `t` SET name = 'Zoë 日本語' WHERE id = 42",
	"   leading and trailing spaces   ",
}

func TestTokenizeIsLossless(t *testing.T) {
	for _, sql := range highlightSamples {
		var joined strings.Builder
		for _, tok := range tokenize(sql) {
			joined.WriteString(tok.text)
		}
		if joined.String() != sql {
			t.Errorf("tokens do not add up to the input:\n got %q\nwant %q", joined.String(), sql)
		}
	}
}

func TestHighlightKeepsTextUnchanged(t *testing.T) {
	for _, sql := range highlightSamples {
		if got := ansi.Strip(highlightSQL(sql)); got != sql {
			t.Errorf("highlighting changed the text:\n got %q\nwant %q", got, sql)
		}
	}
}

func TestHighlightColoursTokens(t *testing.T) {
	out := highlightSQL("SELECT count(*) FROM t WHERE name = 'x' AND n = 5 -- note")
	for _, want := range []string{
		keywordStyle.Render("SELECT"), keywordStyle.Render("WHERE"), functionStyle.Render("count"),
		stringStyle.Render("'x'"), numberStyle.Render("5"), commentStyle.Render("-- note"),
	} {
		if !strings.Contains(out, want) {
			t.Errorf("highlighted output is missing %q", want)
		}
	}
	if strings.Contains(out, keywordStyle.Render("t")) {
		t.Error("a plain table name must not be styled as a keyword")
	}
}

// lineIsSelfContained reports whether a line leaves no style switched on at
// its end, so that lines can be cut, prefixed and drawn independently.
func lineIsSelfContained(line string) bool {
	last := strings.LastIndex(line, "\x1b[")
	if last < 0 {
		return true
	}
	end := strings.IndexByte(line[last:], 'm')
	if end < 0 {
		return false
	}
	seq := line[last : last+end+1]
	return seq == "\x1b[m" || seq == "\x1b[0m"
}

func TestStatementLinesWrapAndStaySelfContained(t *testing.T) {
	sql := "SELECT 'a very long string literal that has to be wrapped over several lines of the screen' AS s,\n" +
		"       /* and a long comment that also has to be wrapped over more than one line */ col\n" +
		"\tFROM t WHERE id IN (1, 2, 3)"
	const width = 30
	lines := statementLines(sql, width)
	if len(lines) < 6 {
		t.Fatalf("expected the statement to wrap into many lines, got %d", len(lines))
	}
	styled := 0
	for i, line := range lines {
		if w := ansi.StringWidth(line); w > width {
			t.Errorf("line %d is %d cells wide, limit %d: %q", i, w, width, ansi.Strip(line))
		}
		if !lineIsSelfContained(line) {
			t.Errorf("line %d leaves a style switched on: %q", i, line)
		}
		if strings.Contains(line, "\x1b[") {
			styled++
		}
	}
	// Every wrapped line of the long string and comment must carry its colour.
	if styled < 6 {
		t.Errorf("only %d of %d lines are coloured", styled, len(lines))
	}
	// Apart from line breaks and the tab, no text may be lost.
	squash := func(s string) string { return strings.Join(strings.Fields(s), "") }
	if got, want := squash(ansi.Strip(strings.Join(lines, " "))), squash(sql); got != want {
		t.Errorf("wrapping lost text:\n got %q\nwant %q", got, want)
	}
}

func TestDetailViewHighlightsTheStatement(t *testing.T) {
	src := newFake()
	src.fullQuery = "SELECT * FROM orders WHERE id = 1"
	m := loaded(src)
	m = typeKeys(m, "down", "down", "enter")
	content := m.View().Content
	if !strings.Contains(content, keywordStyle.Render("SELECT")) || !strings.Contains(content, numberStyle.Render("1")) {
		t.Errorf("the statement in the detail view is not highlighted:\n%q", content)
	}
}
