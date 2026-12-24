package ui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"mysqltop/internal/db"
	"mysqltop/internal/proc"
	"mysqltop/internal/stats"
)

type fakeSource struct {
	threads      []proc.Thread
	values       map[string]uint64
	at           time.Time
	statusErr    error
	statusCalls  int
	threadCalls  int
	withCommands []bool
	killed       []uint64
	explainErr   error
	explained    []string
	fullQuery    string
	// Optional overrides; the zero values keep the defaults below.
	hostname   string
	versionRaw string
	replica    *db.ReplicaStatus
	plan       *db.Table
	killErr    error
}

func (f *fakeSource) Version() db.Version {
	if f.versionRaw != "" {
		return db.Version{Major: 8, Minor: 0, Patch: 36, Raw: f.versionRaw}
	}
	return db.Version{Major: 8, Minor: 0, Patch: 36, Raw: "8.0.36"}
}

func (f *fakeSource) Hostname() string {
	if f.hostname != "" {
		return f.hostname
	}
	return "testdb"
}

func (f *fakeSource) Caps() db.Caps { return db.Caps{ThreadSource: db.SourcePSProcesslist} }

func (f *fakeSource) Threads(context.Context) ([]proc.Thread, error) {
	f.threadCalls++
	return append([]proc.Thread{}, f.threads...), nil
}

func (f *fakeSource) Status(_ context.Context, withCommands bool) (stats.Sample, error) {
	f.statusCalls++
	f.withCommands = append(f.withCommands, withCommands)
	if f.statusErr != nil {
		return stats.Sample{}, f.statusErr
	}
	values := map[string]uint64{}
	for k, v := range f.values {
		values[k] = v
	}
	return stats.Sample{At: f.at, Values: values}, nil
}

func (f *fakeSource) Replica(context.Context) (*db.ReplicaStatus, error) { return f.replica, nil }

func (f *fakeSource) FullQuery(context.Context, uint64) (string, error) { return f.fullQuery, nil }

func (f *fakeSource) Explain(_ context.Context, _, query string) (*db.Table, error) {
	f.explained = append(f.explained, query)
	if f.explainErr != nil {
		return nil, f.explainErr
	}
	if f.plan != nil {
		return f.plan, nil
	}
	return &db.Table{Columns: []string{"id", "type"}, Rows: [][]string{{"1", "ALL"}}}, nil
}

func (f *fakeSource) Kill(_ context.Context, id uint64) error {
	f.killed = append(f.killed, id)
	return f.killErr
}

func newFake() *fakeSource {
	return &fakeSource{
		at: time.Unix(1000, 0),
		values: map[string]uint64{
			"Uptime": 100, "Questions": 1500, "Threads_connected": 3, "Threads_running": 1,
			"Com_select": 60, "Com_insert": 40,
		},
		threads: []proc.Thread{
			{ID: 1, User: "app", Host: "web-1:5001", DB: "shop", Command: "Query", Time: 12, Info: "SELECT * FROM orders"},
			{ID: 2, User: "app", Host: "web-2:5002", DB: "shop", Command: "Sleep", Time: 300},
			{ID: 3, User: "report", Host: "bi-1:6000", DB: "warehouse", Command: "Query", Time: 90, Info: "SELECT SUM(total) FROM sales"},
		},
		fullQuery: "SELECT * FROM orders WHERE id = 1",
	}
}

// newTestModel returns a model whose timer never fires, sized 100x30.
func newTestModel(src Source) Model {
	m := New(src, Options{Delay: 5 * time.Second})
	m.newTick = func(time.Duration, int) tea.Cmd { return nil }
	return send(m, tea.WindowSizeMsg{Width: 100, Height: 30})
}

func send(m Model, msg tea.Msg) Model {
	next, cmd := m.Update(msg)
	return drain(next.(Model), cmd)
}

// drain runs a command and feeds its messages back until nothing is left.
func drain(m Model, cmd tea.Cmd) Model {
	if cmd == nil {
		return m
	}
	switch msg := cmd().(type) {
	case nil:
		return m
	case tea.BatchMsg:
		for _, c := range msg {
			m = drain(m, c)
		}
		return m
	case tea.QuitMsg:
		return m
	default:
		return send(m, msg)
	}
}

// sendReversed is send, but runs batched commands last-first. The real
// runtime runs a batch concurrently, so results can arrive in any order.
func sendReversed(m Model, msg tea.Msg) Model {
	next, cmd := m.Update(msg)
	return drainReversed(next.(Model), cmd)
}

func drainReversed(m Model, cmd tea.Cmd) Model {
	if cmd == nil {
		return m
	}
	switch msg := cmd().(type) {
	case nil:
		return m
	case tea.BatchMsg:
		for i := len(msg) - 1; i >= 0; i-- {
			m = drainReversed(m, msg[i])
		}
		return m
	case tea.QuitMsg:
		return m
	default:
		return sendReversed(m, msg)
	}
}

func key(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

func typeKeys(m Model, keys ...string) Model {
	for _, k := range keys {
		m = send(m, key(k))
	}
	return m
}

func visibleIDs(m Model) []uint64 {
	out := make([]uint64, len(m.visible))
	for i, t := range m.visible {
		out[i] = t.ID
	}
	return out
}

func sameIDs(a []uint64, b ...uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// loaded returns a model that has completed its first fetch.
func loaded(src Source) Model {
	m := newTestModel(src)
	return drain(m, m.Init())
}

// loadedViewOnly is loaded, but in view-only mode.
func loadedViewOnly(src Source) Model {
	m := New(src, Options{Delay: 5 * time.Second, ViewOnly: true})
	m.newTick = func(time.Duration, int) tea.Cmd { return nil }
	m = send(m, tea.WindowSizeMsg{Width: 100, Height: 30})
	return drain(m, m.Init())
}

func TestFirstFetchPopulatesModel(t *testing.T) {
	src := newFake()
	m := loaded(src)
	if src.statusCalls != 1 || src.threadCalls != 1 {
		t.Fatalf("expected one status and one thread query, got %d and %d", src.statusCalls, src.threadCalls)
	}
	if m.fetching {
		t.Error("fetching should be cleared after the result arrives")
	}
	if m.summary.Questions != 1500 {
		t.Errorf("summary not updated: %+v", m.summary)
	}
	if !sameIDs(visibleIDs(m), 2, 3, 1) {
		t.Errorf("threads should be sorted longest first, got %v", visibleIDs(m))
	}
	if m.selectedID != 2 {
		t.Errorf("first row should be selected, got %d", m.selectedID)
	}
}

func TestTickSkipsWhileFetchingOrPaused(t *testing.T) {
	src := newFake()
	m := loaded(src)

	m.fetching = true
	m = send(m, tickMsg{gen: m.tickGen})
	if src.statusCalls != 1 {
		t.Error("a tick must not start a second fetch while one is in flight")
	}

	m.fetching = false
	m = typeKeys(m, "p")
	if !m.paused {
		t.Fatal("p should pause")
	}
	m = send(m, tickMsg{gen: m.tickGen})
	if src.statusCalls != 1 {
		t.Error("a tick must not fetch while paused")
	}

	m = typeKeys(m, "p")
	m = send(m, tickMsg{gen: m.tickGen})
	if src.statusCalls != 2 {
		t.Errorf("an unpaused idle tick should fetch, calls = %d", src.statusCalls)
	}
}

func TestStaleTickIsIgnored(t *testing.T) {
	src := newFake()
	m := loaded(src)
	send(m, tickMsg{gen: m.tickGen - 1})
	if src.statusCalls != 1 {
		t.Error("a tick from an old timer must be ignored")
	}
}

func TestIntervalRates(t *testing.T) {
	src := newFake()
	m := loaded(src)
	src.at = src.at.Add(10 * time.Second)
	src.values["Questions"] = 2000
	m = send(m, tickMsg{gen: m.tickGen})
	if !m.summary.HasNow || m.summary.QPSNow != 50 {
		t.Errorf("QPSNow = %v (HasNow %v), want 50", m.summary.QPSNow, m.summary.HasNow)
	}
}

func TestToggleIdleAndSort(t *testing.T) {
	m := loaded(newFake())
	m = typeKeys(m, "i")
	if !sameIDs(visibleIDs(m), 3, 1) {
		t.Errorf("idle threads should be hidden, got %v", visibleIDs(m))
	}
	m = typeKeys(m, "o")
	if !sameIDs(visibleIDs(m), 1, 3) {
		t.Errorf("o should reverse the order, got %v", visibleIDs(m))
	}
	m = typeKeys(m, "o", "tab")
	if m.sortKey != proc.SortID || !sameIDs(visibleIDs(m), 1, 3) {
		t.Errorf("tab should move to sorting by id, got key %v order %v", m.sortKey, visibleIDs(m))
	}
}

func TestFilterPrompt(t *testing.T) {
	m := loaded(newFake())
	m = typeKeys(m, "u", "r", "e", "x", "backspace", "p", "enter")
	if m.filter.User != "rep" {
		t.Fatalf("filter.User = %q, want rep", m.filter.User)
	}
	if !sameIDs(visibleIDs(m), 3) {
		t.Errorf("only the report thread should remain, got %v", visibleIDs(m))
	}
	if m.paused {
		t.Error("typing p into a prompt must not pause")
	}

	m = typeKeys(m, "d", "x", "esc")
	if m.filter.DB != "" {
		t.Error("esc should cancel the prompt")
	}
	m = typeKeys(m, "F")
	if m.filter.Active() || len(m.visible) != 3 {
		t.Errorf("F should clear filters, filter=%+v", m.filter)
	}
}

func TestSelectionFollowsThread(t *testing.T) {
	src := newFake()
	m := loaded(src)
	m = typeKeys(m, "down")
	if m.selectedID != 3 {
		t.Fatalf("down should select the second row (thread 3), got %d", m.selectedID)
	}
	// Thread 3 becomes the longest running and moves to the top.
	src.threads[2].Time = 5000
	m = send(m, tickMsg{gen: m.tickGen})
	if !sameIDs(visibleIDs(m), 3, 2, 1) || m.selectedID != 3 {
		t.Errorf("selection should stay on thread 3: order %v selected %d", visibleIDs(m), m.selectedID)
	}
	// The selected thread disappears: selection falls to a remaining row.
	src.threads = src.threads[:2]
	m = send(m, tickMsg{gen: m.tickGen})
	if m.selectedID != 2 {
		t.Errorf("selection should move to a remaining thread, got %d", m.selectedID)
	}
	m = typeKeys(m, "up", "up", "up")
	if m.selectedID != 2 {
		t.Errorf("up at the top should stay on the first row, got %d", m.selectedID)
	}
}

func TestKillNeedsConfirmation(t *testing.T) {
	src := newFake()
	m := loaded(src)
	m = typeKeys(m, "k", "n")
	if len(src.killed) != 0 {
		t.Fatal("kill must not run without confirmation")
	}
	m = typeKeys(m, "k", "enter")
	if len(src.killed) != 0 {
		t.Fatal("enter must not confirm a kill")
	}
	m = typeKeys(m, "k", "y")
	if len(src.killed) != 1 || src.killed[0] != 2 {
		t.Fatalf("expected thread 2 to be killed, got %v", src.killed)
	}
	if !strings.Contains(m.notice, "2") {
		t.Errorf("expected a notice about the kill, got %q", m.notice)
	}
}

func TestDelayPrompt(t *testing.T) {
	m := loaded(newFake())
	gen := m.tickGen
	m = typeKeys(m, "s", "0", ".", "2", "enter")
	if m.delay != 5*time.Second || m.tickGen != gen {
		t.Errorf("a delay under one second must be rejected, delay = %v", m.delay)
	}
	m = typeKeys(m, "s", "2", "enter")
	if m.delay != 2*time.Second || m.tickGen == gen {
		t.Errorf("delay = %v, tickGen changed = %v", m.delay, m.tickGen != gen)
	}
}

func TestCommandsViewFetchesCommandCountersOnly(t *testing.T) {
	src := newFake()
	m := loaded(src)
	m = typeKeys(m, "c")
	if m.mode != viewCommands {
		t.Fatal("c should open the command summary")
	}
	if len(src.withCommands) != 2 || !src.withCommands[1] {
		t.Errorf("opening the command view should fetch command counters: %v", src.withCommands)
	}
	if src.threadCalls != 1 {
		t.Errorf("the command view should not query threads, calls = %d", src.threadCalls)
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "select") {
		t.Error("command view should list the select counter")
	}
	m = typeKeys(m, "t")
	if m.mode != viewThreads {
		t.Error("t should return to the thread view")
	}
}

func TestDetailAndExplain(t *testing.T) {
	src := newFake()
	m := loaded(src)
	m = typeKeys(m, "down", "down", "enter")
	if m.mode != viewDetail || m.detail.thread.ID != 1 {
		t.Fatalf("enter should open the detail of thread 1, mode %v thread %d", m.mode, m.detail.thread.ID)
	}
	if m.detail.query != src.fullQuery {
		t.Errorf("full query not loaded: %q", m.detail.query)
	}
	m = typeKeys(m, "e")
	if len(src.explained) != 1 || src.explained[0] != src.fullQuery {
		t.Fatalf("explain should use the full query, got %v", src.explained)
	}
	out := ansi.Strip(m.View().Content)
	if !strings.Contains(out, "WHERE id = 1") || !strings.Contains(out, "ALL") {
		t.Errorf("detail view should show the query and the plan:\n%s", out)
	}
	m = typeKeys(m, "esc")
	if m.mode != viewThreads {
		t.Error("esc should return to the thread view")
	}
}

func TestExplainFromListShowsPlanInAnyArrivalOrder(t *testing.T) {
	for name, deliver := range map[string]func(Model, tea.Msg) Model{"in order": send, "reversed": sendReversed} {
		src := newFake()
		m := loaded(src)
		m = typeKeys(m, "down", "down") // thread 1, which has a statement
		m = deliver(m, key("e"))
		out := ansi.Strip(m.View().Content)
		if m.detail.loading || m.detail.explaining {
			t.Errorf("%s: still loading=%v explaining=%v", name, m.detail.loading, m.detail.explaining)
		}
		for _, want := range []string{"WHERE id = 1", "Execution plan", "ALL"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: screen is missing %q:\n%s", name, want, out)
			}
		}
	}
}

func TestExplainFailureIsShownInAnyArrivalOrder(t *testing.T) {
	for name, deliver := range map[string]func(Model, tea.Msg) Model{"in order": send, "reversed": sendReversed} {
		src := newFake()
		src.explainErr = errors.New("You have an error in your SQL syntax")
		m := loaded(src)
		m = typeKeys(m, "down", "down")
		m = deliver(m, key("e"))
		out := ansi.Strip(m.View().Content)
		for _, want := range []string{"WHERE id = 1", "Explain failed", "error in your SQL syntax"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: screen is missing %q:\n%s", name, want, out)
			}
		}
	}
}

func TestExplainFailureOnCutOffStatementSaysWhy(t *testing.T) {
	src := newFake()
	src.fullQuery = "SELECT " + strings.Repeat("x", 1017) // 1024 bytes: all the server kept
	src.explainErr = errors.New("You have an error in your SQL syntax")
	m := loaded(src)
	m = typeKeys(m, "down", "down", "e")
	out := ansi.Strip(m.View().Content)
	if !strings.Contains(out, "first 1024 bytes") {
		t.Errorf("the screen should say the statement was cut off:\n%s", out)
	}

	src.fullQuery = "SELECT broken"
	m = loaded(src)
	m = typeKeys(m, "down", "down", "e")
	if strings.Contains(ansi.Strip(m.View().Content), "first 1024 bytes") {
		t.Error("a short statement must not be reported as cut off")
	}
}

func TestExplainWithNoStatementSaysSo(t *testing.T) {
	src := newFake()
	src.fullQuery = ""
	m := loaded(src)
	m = typeKeys(m, "e") // thread 2 is sleeping
	if len(src.explained) != 0 {
		t.Error("there is nothing to explain, so EXPLAIN must not be sent")
	}
	out := ansi.Strip(m.View().Content)
	if !strings.Contains(out, "Nothing to explain") {
		t.Errorf("screen should say there is nothing to explain:\n%s", out)
	}
}

func TestDetailFooterShowsDetailKeys(t *testing.T) {
	m := loaded(newFake())
	m = typeKeys(m, "down", "down", "enter")
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	footer := lines[len(lines)-1]
	for _, want := range []string{"e explain", "esc back"} {
		if !strings.Contains(footer, want) {
			t.Errorf("detail footer is missing %q: %q", want, footer)
		}
	}
}

func TestFetchErrorKeepsData(t *testing.T) {
	src := newFake()
	m := loaded(src)
	src.statusErr = errors.New("connection refused")
	m = send(m, tickMsg{gen: m.tickGen})
	if m.err == nil || len(m.visible) != 3 {
		t.Fatalf("error should be recorded and old threads kept: err=%v threads=%d", m.err, len(m.visible))
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "connection refused") {
		t.Error("the error should be shown")
	}
	src.statusErr = nil
	m = send(m, tickMsg{gen: m.tickGen})
	if m.err != nil {
		t.Error("a successful fetch should clear the error")
	}
}

func TestViewFitsWindow(t *testing.T) {
	src := newFake()
	for i := 0; i < 100; i++ {
		src.threads = append(src.threads, proc.Thread{
			ID: uint64(100 + i), User: "bulk", Host: "host-with-a-rather-long-name.example.test:3306",
			DB: "shop", Command: "Query", Time: int64(i),
			Info: "SELECT " + strings.Repeat("a_long_column_name, ", 20) + "1\nFROM t",
		})
	}
	m := loaded(src)
	for _, size := range [][2]int{{100, 30}, {60, 12}, {200, 50}} {
		m = send(m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		view := m.View()
		if !view.AltScreen {
			t.Error("the view should use the alternate screen")
		}
		lines := strings.Split(view.Content, "\n")
		if len(lines) > size[1] {
			t.Errorf("%dx%d: view has %d lines", size[0], size[1], len(lines))
		}
		for i, line := range lines {
			if w := ansi.StringWidth(line); w > size[0] {
				t.Errorf("%dx%d: line %d is %d cells wide", size[0], size[1], i, w)
			}
		}
	}
	out := ansi.Strip(m.View().Content)
	for _, want := range []string{"8.0.36", "testdb", "bulk", "Queries"} {
		if !strings.Contains(out, want) {
			t.Errorf("view is missing %q", want)
		}
	}
}

func TestSelectionStaysOnScreen(t *testing.T) {
	src := newFake()
	for i := 0; i < 100; i++ {
		src.threads = append(src.threads, proc.Thread{ID: uint64(100 + i), User: "bulk", Command: "Query", Time: 1})
	}
	m := loaded(src)
	for i := 0; i < 60; i++ {
		m = typeKeys(m, "down")
	}
	rows := m.listHeight()
	if m.selected < m.offset || m.selected >= m.offset+rows {
		t.Errorf("selected row %d is outside the window [%d, %d)", m.selected, m.offset, m.offset+rows)
	}
}

func TestQuit(t *testing.T) {
	m := loaded(newFake())
	_, cmd := m.Update(key("q"))
	if cmd == nil {
		t.Fatal("q should return a command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("q should quit")
	}
}

func TestSnapshot(t *testing.T) {
	out, err := Snapshot(context.Background(), newFake(), Options{Delay: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "\x1b") {
		t.Error("batch output must not contain escape codes")
	}
	for _, want := range []string{"8.0.36", "SELECT * FROM orders", "report"} {
		if !strings.Contains(out, want) {
			t.Errorf("snapshot is missing %q:\n%s", want, out)
		}
	}
}

func TestViewOnlyNeverExplainsOrKills(t *testing.T) {
	src := newFake()
	m := loadedViewOnly(src)

	m = typeKeys(m, "e")
	if m.mode != viewThreads || !strings.Contains(m.notice, "view-only") {
		t.Errorf("e in the list should only say explain is off, mode %v notice %q", m.mode, m.notice)
	}
	m = typeKeys(m, "k")
	if !strings.Contains(m.notice, "view-only") {
		t.Errorf("k in the list should say kill is off, notice %q", m.notice)
	}
	m = typeKeys(m, "y") // would confirm a kill if one had been offered

	m = typeKeys(m, "enter")
	if m.mode != viewDetail || m.detail.query != src.fullQuery {
		t.Fatalf("the statement view must still work, mode %v query %q", m.mode, m.detail.query)
	}
	out := ansi.Strip(m.View().Content)
	if strings.Contains(out, "to explain") || strings.Contains(out, "e explain") || strings.Contains(out, "k kill") {
		t.Errorf("view-only detail view should not offer explain or kill:\n%s", out)
	}
	m = typeKeys(m, "e")
	m = typeKeys(m, "k", "y")
	if m.mode != viewDetail {
		t.Errorf("e and k should leave the detail view open, mode %v", m.mode)
	}

	if len(src.explained) != 0 || len(src.killed) != 0 {
		t.Errorf("view-only mode sent explain %v, kill %v", src.explained, src.killed)
	}
}

func TestViewOnlyScreenSaysSo(t *testing.T) {
	m := loadedViewOnly(newFake())
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	if !strings.Contains(lines[0], "VIEW ONLY") {
		t.Errorf("the title should show the mode: %q", lines[0])
	}
	footer := lines[len(lines)-1]
	if strings.Contains(footer, "explain") || strings.Contains(footer, "kill") {
		t.Errorf("view-only footer should not offer explain or kill: %q", footer)
	}
	help := ansi.Strip(typeKeys(m, "?").View().Content)
	if !strings.Contains(help, "disabled") {
		t.Errorf("help should say explain and kill are disabled:\n%s", help)
	}
}

// The switch must hold even if some code path forgets to check it.
func TestViewOnlySourceRefusesExplainAndKill(t *testing.T) {
	src := newFake()
	m := New(src, Options{Delay: time.Second, ViewOnly: true})
	if _, err := m.src.Explain(context.Background(), "shop", "SELECT 1"); err == nil {
		t.Error("explain should be refused")
	}
	if err := m.src.Kill(context.Background(), 1); err == nil {
		t.Error("kill should be refused")
	}
	if len(src.explained) != 0 || len(src.killed) != 0 {
		t.Errorf("view-only mode sent explain %v, kill %v", src.explained, src.killed)
	}
}
