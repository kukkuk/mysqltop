package ui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"mysqltop/internal/db"
	"mysqltop/internal/proc"
	"mysqltop/internal/stats"
)

var (
	titleStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color("62"))
	pausedStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("11"))
	modeStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("14"))
	labelStyle  = lipgloss.NewStyle().Faint(true)
	valueStyle  = lipgloss.NewStyle().Bold(true)
	headStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("14"))
	idleStyle   = lipgloss.NewStyle().Faint(true)
	activeStyle = lipgloss.NewStyle()
	warnStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	critStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("9"))
	selStyle    = lipgloss.NewStyle().Reverse(true)
	errorStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("9"))
	noticeStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	keyStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("14"))
)

// Thresholds, in seconds, at which an active thread is highlighted.
const (
	warnSeconds = 10
	critSeconds = 60
)

func (m Model) size() (int, int) {
	if m.width <= 0 || m.height <= 0 {
		return 80, 24
	}
	return m.width, m.height
}

func (m Model) headerHeight() int {
	if m.replica != nil {
		return 5
	}
	return 4
}

// listHeight is the number of body rows under the column headings.
func (m Model) listHeight() int {
	_, h := m.size()
	return max(1, h-m.headerHeight()-2)
}

// fit truncates or pads s to exactly w cells.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w, "…")
	if pad := w - ansi.StringWidth(s); pad > 0 {
		s += strings.Repeat(" ", pad)
	}
	return s
}

func fitRight(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w, "…")
	if pad := w - ansi.StringWidth(s); pad > 0 {
		s = strings.Repeat(" ", pad) + s
	}
	return s
}

func kv(label, value string) string {
	return labelStyle.Render(label) + " " + valueStyle.Render(value)
}

func row(parts ...string) string {
	return " " + strings.Join(parts, "   ")
}

func mixText(mx stats.Mix) string {
	return fmt.Sprintf("%02.0f/%02.0f/%02.0f/%02.0f", mx.Select, mx.Insert, mx.Update, mx.Delete)
}

func pct(value float64, known bool) string {
	if !known {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", value)
}

func age(secs int64) string {
	switch {
	case secs < 0:
		return "0s"
	case secs < 60:
		return fmt.Sprintf("%ds", secs)
	case secs < 3600:
		return fmt.Sprintf("%dm%02ds", secs/60, secs%60)
	case secs < 86400:
		return fmt.Sprintf("%dh%02dm", secs/3600, secs%3600/60)
	}
	return fmt.Sprintf("%dd%02dh", secs/86400, secs%86400/3600)
}

func (m Model) headerLines(w int) []string {
	s := m.summary
	left := fmt.Sprintf(" mysqltop │ MySQL %s on %s", cleanLine(m.src.Version().Raw), cleanLine(m.src.Hostname()))
	right := ""
	if m.cur != nil {
		right = fmt.Sprintf("up %s  %s ", stats.Uptime(s.Uptime), m.cur.At.Format("15:04:05"))
	}
	badge := ""
	if m.viewOnly {
		badge = modeStyle.Render(" VIEW ONLY ")
	}
	if m.paused {
		badge += pausedStyle.Render(" PAUSED ")
	}
	leftWidth := max(0, w-ansi.StringWidth(right)-ansi.StringWidth(badge))
	title := titleStyle.Render(fit(left, leftWidth)) + badge + titleStyle.Render(right)

	now := func(v string) string {
		if !s.HasNow {
			return "-"
		}
		return v
	}
	line2 := row(
		kv("Queries", stats.Human(float64(s.Questions))),
		kv("qps", stats.Human(s.QPSAvg))+" "+kv("now", now(stats.Human(s.QPSNow))),
		kv("Slow", stats.Human(float64(s.SlowTotal)))+" "+kv("now", now(stats.Human(s.SlowNow)+"/s")),
		kv("Se/In/Up/De %", mixText(s.MixTotal))+" "+kv("now", now(mixText(s.MixNow))),
	)
	line3 := row(
		kv("Threads", fmt.Sprintf("%d connected, %d running, %d cached", s.ThreadsConnected, s.ThreadsRunning, s.ThreadsCached)),
		kv("Net in/out B/s", stats.Human(s.BytesInAvg)+"/"+stats.Human(s.BytesOutAvg))+" "+
			kv("now", now(stats.Human(s.BytesInNow)+"/"+stats.Human(s.BytesOutNow))),
	)
	parts := []string{
		kv("Key efficiency", pct(s.KeyEfficiency, s.KeyEfficiencyKnown)),
		kv("Buffer pool hit", pct(s.BufferPoolHit, s.BufferPoolHitKnown)),
	}
	if s.HasQueryCache {
		parts = append(parts, kv("Query cache hits/s", now(stats.Human(s.QcacheHitsNow))))
	}
	parts = append(parts, kv("Threads via", m.src.Caps().ThreadSource.String()))
	lines := []string{title, line2, line3, row(parts...)}

	if r := m.replica; r != nil {
		lag := "unknown"
		if r.LagKnown {
			lag = age(r.SecondsBehind)
		}
		healthy := r.IORunning == "Yes" && r.SQLRunning == "Yes"
		state := fmt.Sprintf("IO %s, SQL %s, lag %s", r.IORunning, r.SQLRunning, lag)
		if healthy {
			state = valueStyle.Render(state)
		} else {
			state = errorStyle.Render(state)
		}
		line := " " + labelStyle.Render("Replica of") + " " + valueStyle.Render(r.SourceHost) + "   " + state
		if r.LastError != "" {
			line += "   " + errorStyle.Render(r.LastError)
		}
		lines = append(lines, line)
	}
	return lines
}

type columns struct{ id, user, host, db, time, cmd, query int }

func threadColumns(w int) columns {
	c := columns{id: 9, user: 12, host: 18, db: 12, time: 7, cmd: 8}
	if w < 90 {
		c.host, c.db, c.user = 12, 8, 10
	}
	c.query = max(0, w-(c.id+c.user+c.host+c.db+c.time+c.cmd+6))
	return c
}

func (c columns) line(id, user, host, db, time, cmd, query string) string {
	return strings.Join([]string{
		fitRight(id, c.id), fit(user, c.user), fit(host, c.host), fit(db, c.db),
		fitRight(time, c.time), fit(cmd, c.cmd), fit(query, c.query),
	}, " ")
}

func (m Model) threadHeading(w int) string {
	names := map[proc.SortKey]string{}
	arrow := "↓"
	if m.reverse {
		arrow = "↑"
	}
	names[m.sortKey] = arrow
	c := threadColumns(w)
	return headStyle.Render(c.line(
		"Id"+names[proc.SortID], "User"+names[proc.SortUser], "Host"+names[proc.SortHost],
		"DB"+names[proc.SortDB], "Time"+names[proc.SortTime], "Cmd", "Query or state",
	))
}

// threadLines renders rows [from, to) of the visible threads.
func (m Model) threadLines(w, from, to int, markSelected bool) []string {
	c := threadColumns(w)
	to = min(to, len(m.visible))
	lines := make([]string, 0, max(0, to-from))
	for i := from; i < to; i++ {
		t := m.visible[i]
		text := strings.Join(strings.Fields(t.Info), " ")
		if text == "" {
			text = t.State
		}
		line := c.line(fmt.Sprint(t.ID), t.User, t.Host, t.DB, age(t.Time), t.Command, text)
		style := activeStyle
		switch {
		case markSelected && i == m.selected:
			style = selStyle
		case t.IsIdle():
			style = idleStyle
		case t.Time >= critSeconds:
			style = critStyle
		case t.Time >= warnSeconds:
			style = warnStyle
		}
		lines = append(lines, style.Render(line))
	}
	return lines
}

func (m Model) commandLines(w int) []string {
	nameWidth := max(10, min(34, w-46))
	heading := headStyle.Render(fit("Command", nameWidth) + " " + fitRight("Total", 10) + " " + fitRight("%", 6) +
		" " + fitRight("Last interval", 14) + " " + fitRight("%", 6))
	lines := []string{heading}
	if m.cur == nil || !m.hasCommands {
		return append(lines, labelStyle.Render(" Loading command counters…"))
	}
	commands := stats.Commands(m.prev, *m.cur)
	offset := min(m.cmdOffset, max(0, len(commands)-m.listHeight()))
	for _, c := range commands[offset:] {
		lines = append(lines, fit(cleanLine(c.Name), nameWidth)+" "+fitRight(stats.Human(float64(c.Total)), 10)+" "+
			fitRight(fmt.Sprintf("%.1f", c.Pct), 6)+" "+fitRight(stats.Human(float64(c.Delta)), 14)+" "+
			fitRight(fmt.Sprintf("%.1f", c.DeltaPct), 6))
	}
	return lines
}

func (m Model) detailLines(w int) []string {
	d := m.detail
	t := d.thread
	lines := []string{
		headStyle.Render(fit(fmt.Sprintf("Thread %d", t.ID), w)),
		row(kv("User", t.User), kv("Host", t.Host), kv("DB", orDash(t.DB))),
		row(kv("Command", t.Command), kv("Time", age(t.Time)), kv("State", orDash(t.State))),
		"",
	}
	switch {
	case d.loading:
		lines = append(lines, labelStyle.Render(" Loading statement…"))
	case d.queryErr != nil:
		lines = append(lines, " "+errorStyle.Render("Could not read the statement: "+oneLine(d.queryErr.Error())))
	case d.query == "":
		lines = append(lines, labelStyle.Render(" No statement: the thread is idle or has gone."))
	default:
		for _, line := range statementLines(d.query, max(1, w-2)) {
			lines = append(lines, " "+line)
		}
	}
	lines = append(lines, "")
	switch {
	case d.explaining:
		lines = append(lines, labelStyle.Render(" Explaining…"))
	case d.explainErr != nil:
		message := lipgloss.NewStyle().Width(max(1, w-2)).Render("Explain failed: " + oneLine(d.explainErr.Error()))
		for _, line := range strings.Split(message, "\n") {
			lines = append(lines, " "+errorStyle.Render(line))
		}
		if db.MaybeTruncated(d.query) {
			note := lipgloss.NewStyle().Width(max(1, w-2)).Render(
				"The server only kept the first 1024 bytes of this statement, so it cannot be explained.")
			lines = append(lines, "")
			for _, line := range strings.Split(note, "\n") {
				lines = append(lines, " "+noticeStyle.Render(line))
			}
		}
	case d.nothing:
		lines = append(lines, " "+noticeStyle.Render("Nothing to explain: this thread has no statement."))
	case d.plan == nil && d.query != "" && !m.viewOnly:
		lines = append(lines, " "+labelStyle.Render("Press ")+keyStyle.Render("e")+labelStyle.Render(" to explain this statement."))
	case d.plan != nil:
		lines = append(lines, headStyle.Render(" Execution plan (EXPLAIN)"))
		nameWidth := 0
		for _, col := range d.plan.Columns {
			nameWidth = max(nameWidth, ansi.StringWidth(col))
		}
		for i, planRow := range d.plan.Rows {
			lines = append(lines, valueStyle.Render(fmt.Sprintf(" Step %d", i+1)))
			for j, col := range d.plan.Columns {
				lines = append(lines, " "+labelStyle.Render(fitRight(col, nameWidth))+"  "+planRow[j])
			}
		}
	}
	avail := m.listHeight() + 1
	offset := min(d.scroll, max(0, len(lines)-avail))
	return lines[offset:]
}

// oneLine flattens text for a single-line message. Error messages go through
// here, and server errors quote other users' statements and names.
func oneLine(s string) string {
	return strings.Join(strings.Fields(cleanLine(s)), " ")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

var helpText = []struct {
	keys, text string
	acts       bool // acts on another session, so it is off in view-only mode
}{
	{keys: "↑ ↓ PgUp PgDn", text: "select a thread, or scroll"},
	{keys: "Enter, f", text: "show the selected thread's full statement"},
	{keys: "e", text: "explain the selected thread's statement", acts: true},
	{keys: "k", text: "kill the selected thread (asks first)", acts: true},
	{keys: "u  d  h", text: "filter by user, database or host"},
	{keys: "F", text: "clear the filters"},
	{keys: "i", text: "show or hide idle threads"},
	{keys: "Tab", text: "sort by the next column"},
	{keys: "o", text: "reverse the sort order"},
	{keys: "c", text: "command summary"},
	{keys: "t, Esc", text: "back to the thread list"},
	{keys: "s", text: "change the refresh delay"},
	{keys: "p", text: "pause or resume refreshing"},
	{keys: "Space, r", text: "refresh now"},
	{keys: "q, Ctrl+C", text: "quit"},
}

func (m Model) helpLines() []string {
	lines := []string{headStyle.Render("Keys"), ""}
	for _, h := range helpText {
		if h.acts && m.viewOnly {
			continue
		}
		lines = append(lines, " "+keyStyle.Render(fit(h.keys, 16))+h.text)
	}
	if m.viewOnly {
		lines = append(lines, "", " "+noticeStyle.Render("View-only mode: explain and kill are disabled."))
	}
	return append(lines, "", labelStyle.Render(" Press any key to return."))
}

func (m Model) footer(w int) string {
	switch m.input {
	case inputUser:
		return "Filter user: " + m.inputText + "█"
	case inputDB:
		return "Filter database: " + m.inputText + "█"
	case inputHost:
		return "Filter host: " + m.inputText + "█"
	case inputDelay:
		return "Refresh delay in seconds: " + m.inputText + "█"
	case inputKill:
		return errorStyle.Render(fmt.Sprintf("Kill thread %d? Press y to confirm, any other key to cancel.", m.killID))
	}
	if m.err != nil {
		return errorStyle.Render("Error: " + oneLine(m.err.Error()))
	}
	if m.notice != "" {
		return noticeStyle.Render(m.notice)
	}

	var status []string
	if m.mode == viewThreads {
		status = append(status, fmt.Sprintf("%d/%d threads", len(m.visible), len(m.threads)))
		for _, f := range [][2]string{{"user", m.filter.User}, {"db", m.filter.DB}, {"host", m.filter.Host}} {
			if f[1] != "" {
				status = append(status, f[0]+"="+f[1])
			}
		}
		if m.filter.HideIdle {
			status = append(status, "idle hidden")
		}
	}
	status = append(status, "every "+m.delay.String())
	right := strings.Join(status, " · ")

	hint := func(k, text string) string { return keyStyle.Render(k) + " " + labelStyle.Render(text) }
	// The hints for keys that act on another session, off in view-only mode.
	var acts []string
	if !m.viewOnly {
		acts = []string{hint("e", "explain"), hint("k", "kill")}
	}
	hints := append([]string{hint("?", "help"), hint("q", "quit"), hint("enter", "detail")}, acts...)
	hints = append(hints, hint("u/d/h", "filter"), hint("i", "idle"), hint("c", "commands"), hint("p", "pause"))
	switch m.mode {
	case viewDetail:
		hints = append(acts, hint("↑↓", "scroll"), hint("esc", "back"), hint("?", "help"))
	case viewCommands:
		hints = []string{hint("t", "threads"), hint("↑↓", "scroll"), hint("p", "pause"), hint("s", "delay"), hint("?", "help"), hint("q", "quit")}
	}
	left := strings.Join(hints, "  ")
	leftWidth := w - ansi.StringWidth(right) - 1
	if leftWidth < 10 {
		return fit(left, w)
	}
	return fit(left, leftWidth) + " " + labelStyle.Render(right)
}

// View renders the screen.
func (m Model) View() tea.View {
	w, h := m.size()
	lines := m.headerLines(w)

	var body []string
	switch m.mode {
	case viewHelp:
		body = m.helpLines()
	case viewDetail:
		body = m.detailLines(w)
	case viewCommands:
		body = m.commandLines(w)
	default:
		body = append([]string{m.threadHeading(w)}, m.threadLines(w, m.offset, m.offset+m.listHeight(), true)...)
	}
	bodyHeight := max(0, h-len(lines)-1)
	if len(body) > bodyHeight {
		body = body[:bodyHeight]
	}
	lines = append(lines, body...)
	for len(lines) < h-1 {
		lines = append(lines, "")
	}
	lines = append(lines, m.footer(w))
	if len(lines) > h {
		lines = lines[len(lines)-h:]
	}
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, w, "")
	}

	view := tea.NewView(strings.Join(lines, "\n"))
	view.AltScreen = true
	return view
}

// snapshotWidth is the line width of batch output.
const snapshotWidth = 160

// Snapshot reads the server once and returns a plain-text report, for batch
// mode. It has no interval figures because it takes a single sample.
func Snapshot(ctx context.Context, src Source, opts Options) (string, error) {
	m := New(src, opts)
	sample, err := src.Status(ctx, false)
	if err != nil {
		return "", err
	}
	if m.threads, err = src.Threads(ctx); err != nil {
		return "", err
	}
	m.threads = cleanThreads(m.threads)
	replica, _ := src.Replica(ctx)
	m.replica = cleanReplica(replica)
	m.cur = &sample
	m.summary = stats.Summarize(nil, sample)
	m.rebuild()

	lines := m.headerLines(snapshotWidth)
	lines = append(lines, "", m.threadHeading(snapshotWidth))
	lines = append(lines, m.threadLines(snapshotWidth, 0, len(m.visible), false)...)
	var out strings.Builder
	for _, line := range lines {
		out.WriteString(strings.TrimRight(ansi.Strip(line), " "))
		out.WriteByte('\n')
	}
	return out.String(), nil
}
