package ui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"mysqltop/internal/db"
	"mysqltop/internal/proc"
)

// Statements, account names, schema names and error messages are written by
// other database users, so they are untrusted input to the terminal of
// whoever is watching. Everything the server sends goes through clean or
// cleanLine before it is shown: no control character survives, so server
// text can never move the cursor, change the title or talk to the terminal.

// replacement stands in for a character that was removed.
const replacement = '�'

// clean makes multi-line server text safe to print. Line breaks and tabs
// stay, carriage returns go, and every other control character or invalid
// byte becomes the replacement character.
func clean(s string) string { return sanitize(s, true) }

// cleanLine is clean for single-line values such as names: line breaks, tabs
// and carriage returns become spaces.
func cleanLine(s string) string { return sanitize(s, false) }

func sanitize(s string, multiline bool) string {
	first := firstUnsafe(s, multiline)
	if first < 0 {
		return s // the usual case: nothing to change, nothing allocated
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	b.WriteString(s[:first])
	for i := first; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case safe(r, size, multiline):
			b.WriteString(s[i : i+size])
		case multiline && r == '\r':
			// dropped: "\r\n" becomes "\n", and a lone "\r" cannot overprint
		case !multiline && (r == '\n' || r == '\t' || r == '\r'):
			b.WriteByte(' ')
		default:
			b.WriteRune(replacement)
		}
		i += size
	}
	return b.String()
}

func safe(r rune, size int, multiline bool) bool {
	switch {
	case r == utf8.RuneError && size <= 1:
		return false // invalid UTF-8
	case r == '\n' || r == '\t':
		return multiline
	}
	return !unicode.IsControl(r)
}

// firstUnsafe returns the index of the first byte sanitize would change, or -1.
func firstUnsafe(s string, multiline bool) int {
	for i := 0; i < len(s); {
		if c := s[i]; c >= 0x20 && c < 0x7f {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if !safe(r, size, multiline) {
			return i
		}
		i += size
	}
	return -1
}

// cleanThreads cleans a freshly fetched thread list in place.
func cleanThreads(threads []proc.Thread) []proc.Thread {
	for i := range threads {
		t := &threads[i]
		t.User, t.Host, t.DB = cleanLine(t.User), cleanLine(t.Host), cleanLine(t.DB)
		t.Command, t.State = cleanLine(t.Command), cleanLine(t.State)
		t.Info = clean(t.Info)
	}
	return threads
}

func cleanReplica(r *db.ReplicaStatus) *db.ReplicaStatus {
	if r == nil {
		return nil
	}
	c := *r
	c.IORunning, c.SQLRunning = cleanLine(r.IORunning), cleanLine(r.SQLRunning)
	c.SourceHost, c.LastError = cleanLine(r.SourceHost), cleanLine(r.LastError)
	return &c
}

func cleanPlan(plan *db.Table) *db.Table {
	if plan == nil {
		return nil
	}
	c := &db.Table{Columns: make([]string, len(plan.Columns)), Rows: make([][]string, len(plan.Rows))}
	for i, col := range plan.Columns {
		c.Columns[i] = cleanLine(col)
	}
	for i, row := range plan.Rows {
		c.Rows[i] = make([]string, len(row))
		for j, cell := range row {
			c.Rows[i][j] = cleanLine(cell)
		}
	}
	return c
}
