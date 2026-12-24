package ui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// SQL highlighting for the statement view. It is a small scanner rather than
// a parser: statements arrive in any dialect version and are sometimes cut
// off mid-token, and all that is needed is to colour them.

var (
	keywordStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("13"))
	functionStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("14"))
	stringStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	numberStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	commentStyle  = lipgloss.NewStyle().Faint(true).Italic(true)
	identStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("12"))
)

type tokenKind int

const (
	tokPlain tokenKind = iota
	tokKeyword
	tokFunction
	tokString
	tokNumber
	tokComment
	tokIdentifier // a `quoted` name
)

func (k tokenKind) String() string {
	return [...]string{"plain", "keyword", "function", "string", "number", "comment", "identifier"}[k]
}

type token struct {
	kind tokenKind
	text string
}

var keywords = func() map[string]bool {
	words := `ADD ALL ALTER ANALYZE AND AS ASC BEGIN BETWEEN BINARY BY CALL CASE COLLATE COLUMN COMMIT
		CONSTRAINT CREATE CROSS DATABASE DEFAULT DELAYED DELETE DESC DISTINCT DIV DO DROP DUPLICATE ELSE END
		ESCAPE EXCEPT EXISTS EXPLAIN FALSE FOLLOWING FOR FORCE FOREIGN FROM FUNCTION GROUP HAVING
		HIGH_PRIORITY IF IGNORE IN INDEX INFILE INNER INSERT INTERSECT INTERVAL INTO IS JOIN KEY LEFT LIKE
		LIMIT LOAD LOCK LOW_PRIORITY MOD NATURAL NOT NULL OFFSET ON OR ORDER OUTER OUTFILE OVER PARTITION
		PRECEDING PRIMARY PROCEDURE RECURSIVE REFERENCES REGEXP RENAME REPLACE RIGHT RLIKE ROLLBACK SCHEMA
		SELECT SET SHOW SQL_CALC_FOUND_ROWS SQL_NO_CACHE START STRAIGHT_JOIN TABLE TABLES TEMPORARY THEN
		TRANSACTION TRIGGER TRUE TRUNCATE UNBOUNDED UNION UNIQUE UNLOCK UPDATE USE USING VALUES VIEW WHEN
		WHERE WITH XOR`
	set := map[string]bool{}
	for _, w := range strings.Fields(words) {
		set[w] = true
	}
	return set
}()

func isWordStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isWordPart(c byte) bool { return isWordStart(c) || isDigit(c) || c == '$' }

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// quotedEnd returns the index just past a quoted run starting at s[start].
// A doubled quote, or a backslash-escaped character when backslash is true,
// does not end it. An unterminated run extends to the end of s.
func quotedEnd(s string, start int, backslash bool) int {
	quote := s[start]
	for i := start + 1; i < len(s); i++ {
		switch {
		case backslash && s[i] == '\\':
			i++
		case s[i] == quote:
			if i+1 < len(s) && s[i+1] == quote {
				i++
				continue
			}
			return i + 1
		}
	}
	return len(s)
}

func lineEnd(s string, start int) int {
	if i := strings.IndexByte(s[start:], '\n'); i >= 0 {
		return start + i
	}
	return len(s)
}

// tokenize splits a statement into tokens. The token texts, joined, are
// exactly the input.
func tokenize(s string) []token {
	var tokens []token
	emit := func(kind tokenKind, from, to int) int {
		tokens = append(tokens, token{kind: kind, text: s[from:to]})
		return to
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case isSpace(c):
			j := i
			for j < len(s) && isSpace(s[j]) {
				j++
			}
			i = emit(tokPlain, i, j)

		case c == '\'' || c == '"':
			i = emit(tokString, i, quotedEnd(s, i, true))

		case c == '`':
			i = emit(tokIdentifier, i, quotedEnd(s, i, false))

		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			end := len(s)
			if j := strings.Index(s[i+2:], "*/"); j >= 0 {
				end = i + 2 + j + 2
			}
			i = emit(tokComment, i, end)

		case c == '#':
			i = emit(tokComment, i, lineEnd(s, i))

		// MySQL only treats "--" as a comment when whitespace follows it.
		case c == '-' && i+2 < len(s) && s[i+1] == '-' && isSpace(s[i+2]),
			c == '-' && i+2 == len(s) && s[i+1] == '-':
			i = emit(tokComment, i, lineEnd(s, i))

		case isDigit(c):
			j := i
			for j < len(s) && (isWordPart(s[j]) || s[j] == '.') {
				j++
			}
			i = emit(tokNumber, i, j)

		case c == '@':
			j := i
			for j < len(s) && s[j] == '@' {
				j++
			}
			for j < len(s) && (isWordPart(s[j]) || s[j] == '.') {
				j++
			}
			i = emit(tokPlain, i, j)

		case isWordStart(c):
			j := i
			for j < len(s) && isWordPart(s[j]) {
				j++
			}
			kind := tokPlain
			switch {
			case keywords[strings.ToUpper(s[i:j])]:
				kind = tokKeyword
			case j < len(s) && s[j] == '(':
				kind = tokFunction
			}
			i = emit(kind, i, j)

		default:
			i = emit(tokPlain, i, i+1)
		}
	}
	return tokens
}

func (k tokenKind) style() (lipgloss.Style, bool) {
	switch k {
	case tokKeyword:
		return keywordStyle, true
	case tokFunction:
		return functionStyle, true
	case tokString:
		return stringStyle, true
	case tokNumber:
		return numberStyle, true
	case tokComment:
		return commentStyle, true
	case tokIdentifier:
		return identStyle, true
	}
	return lipgloss.Style{}, false
}

// highlightSQL returns the statement with colour added and nothing else
// changed. Tokens that span lines are coloured one line at a time, so no
// line leaves a style switched on.
func highlightSQL(s string) string {
	var out strings.Builder
	for _, tok := range tokenize(s) {
		style, styled := tok.kind.style()
		if !styled {
			out.WriteString(tok.text)
			continue
		}
		for i, part := range strings.Split(tok.text, "\n") {
			if i > 0 {
				out.WriteByte('\n')
			}
			if part != "" {
				out.WriteString(style.Render(part))
			}
		}
	}
	return out.String()
}

// statementLines returns a statement highlighted and wrapped to width.
func statementLines(statement string, width int) []string {
	text := strings.ReplaceAll(clean(statement), "\t", "    ")
	return strings.Split(lipgloss.Wrap(highlightSQL(text), width, ""), "\n")
}
