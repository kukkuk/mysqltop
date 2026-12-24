// Package ui is the terminal interface.
package ui

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	tea "charm.land/bubbletea/v2"

	"mysqltop/internal/config"
	"mysqltop/internal/db"
	"mysqltop/internal/proc"
	"mysqltop/internal/stats"
)

// queryTimeout bounds every query the UI sends.
const queryTimeout = 10 * time.Second

// Source is the server being watched. *db.Client implements it.
type Source interface {
	Version() db.Version
	Hostname() string
	Caps() db.Caps
	Threads(ctx context.Context) ([]proc.Thread, error)
	Status(ctx context.Context, withCommands bool) (stats.Sample, error)
	Replica(ctx context.Context) (*db.ReplicaStatus, error)
	FullQuery(ctx context.Context, id uint64) (string, error)
	Explain(ctx context.Context, database, query string) (*db.Table, error)
	Kill(ctx context.Context, id uint64) error
}

// Options are the display settings the UI starts with.
type Options struct {
	Delay    time.Duration
	HideIdle bool
	// ViewOnly turns off everything that acts on another session: explain
	// and kill. The tool then only reads server status and the thread list.
	ViewOnly bool
}

var errViewOnly = errors.New("disabled in view-only mode")

// viewOnlySource refuses the calls that act on another session, so view-only
// mode holds even if a key handler forgets to check it.
type viewOnlySource struct{ Source }

func (viewOnlySource) Explain(context.Context, string, string) (*db.Table, error) {
	return nil, errViewOnly
}

func (viewOnlySource) Kill(context.Context, uint64) error { return errViewOnly }

const (
	explainOffNotice = "Explain is off in view-only mode"
	killOffNotice    = "Kill is off in view-only mode"
)

type viewMode int

const (
	viewThreads viewMode = iota
	viewCommands
	viewDetail
	viewHelp
)

type inputMode int

const (
	inputNone inputMode = iota
	inputUser
	inputDB
	inputHost
	inputDelay
	inputKill
)

type detailState struct {
	thread     proc.Thread
	query      string
	queryErr   error
	loading    bool
	explaining bool
	plan       *db.Table
	explainErr error
	// nothing is set when an explain was asked for but there is no statement.
	nothing bool
	scroll  int
}

// Model is the Bubble Tea model.
type Model struct {
	src      Source
	viewOnly bool
	delay    time.Duration
	tickGen  int
	newTick  func(time.Duration, int) tea.Cmd

	width, height int
	mode          viewMode
	helpReturn    viewMode
	paused        bool
	fetching      bool

	prev    *stats.Sample
	cur     *stats.Sample
	summary stats.Summary
	// hasCommands is true when cur includes the Com_* counters.
	hasCommands bool
	replica     *db.ReplicaStatus
	err         error
	notice      string

	threads    []proc.Thread // as fetched
	visible    []proc.Thread // filtered and sorted
	filter     proc.Filter
	sortKey    proc.SortKey
	reverse    bool
	selected   int
	selectedID uint64
	offset     int
	cmdOffset  int

	input     inputMode
	inputText string
	killID    uint64

	detail detailState
}

type (
	tickMsg  struct{ gen int }
	fetchMsg struct {
		sample     stats.Sample
		threads    []proc.Thread
		hasThreads bool
		commands   bool // the sample includes the Com_* counters
		replica    *db.ReplicaStatus
		err        error
	}
	queryMsg struct {
		id          uint64
		query       string
		err         error
		thenExplain bool
	}
	explainMsg struct {
		id   uint64
		plan *db.Table
		err  error
	}
	killMsg struct {
		id  uint64
		err error
	}
)

// New creates the model.
func New(src Source, opts Options) Model {
	if opts.ViewOnly {
		src = viewOnlySource{src}
	}
	return Model{
		src:      src,
		viewOnly: opts.ViewOnly,
		delay:    opts.Delay,
		filter:   proc.Filter{HideIdle: opts.HideIdle},
		newTick: func(d time.Duration, gen int) tea.Cmd {
			return tea.Tick(d, func(time.Time) tea.Msg { return tickMsg{gen: gen} })
		},
	}
}

// Init starts the first fetch and the refresh timer.
func (m Model) Init() tea.Cmd {
	return tea.Batch(m.fetch(), m.newTick(m.delay, m.tickGen))
}

// fetch reads one refresh worth of data: only what the current view shows.
func (m Model) fetch() tea.Cmd {
	src := m.src
	commands := m.mode == viewCommands
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
		defer cancel()
		msg := fetchMsg{commands: commands}
		if msg.sample, msg.err = src.Status(ctx, commands); msg.err != nil {
			return msg
		}
		if !commands {
			if msg.threads, msg.err = src.Threads(ctx); msg.err != nil {
				return msg
			}
			msg.hasThreads = true
		}
		// A replication status failure should not hide the rest.
		msg.replica, _ = src.Replica(ctx)
		return msg
	}
}

// startFetch begins a fetch unless one is already running, so slow servers
// never get queries stacked up on them.
func (m Model) startFetch() (Model, tea.Cmd) {
	if m.fetching {
		return m, nil
	}
	m.fetching = true
	return m, m.fetch()
}

// Update handles a message.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clampSelection()
		return m, nil

	case tickMsg:
		if msg.gen != m.tickGen {
			return m, nil
		}
		tick := m.newTick(m.delay, m.tickGen)
		if m.paused {
			return m, tick
		}
		m, fetch := m.startFetch()
		return m, tea.Batch(tick, fetch)

	case fetchMsg:
		m.fetching = false
		if msg.err != nil {
			m.err = msg.err
			return m, nil
		}
		m.err = nil
		m.prev, m.cur = m.cur, &msg.sample
		m.summary = stats.Summarize(m.prev, msg.sample)
		m.hasCommands = msg.commands
		m.replica = cleanReplica(msg.replica)
		if msg.hasThreads {
			m.threads = cleanThreads(msg.threads)
			m.rebuild()
		}
		return m, nil

	case queryMsg:
		if m.mode != viewDetail || m.detail.thread.ID != msg.id {
			return m, nil
		}
		m.detail.loading = false
		m.detail.query, m.detail.queryErr = msg.query, msg.err
		if msg.thenExplain && msg.err == nil {
			// The plan is requested only now, so the statement and the plan
			// can never arrive out of order.
			return m.explain()
		}
		return m, nil

	case explainMsg:
		if m.mode == viewDetail && m.detail.thread.ID == msg.id {
			m.detail.explaining = false
			m.detail.plan, m.detail.explainErr = cleanPlan(msg.plan), msg.err
		}
		return m, nil

	case killMsg:
		if msg.err != nil {
			m.notice = fmt.Sprintf("Kill %d failed: %s", msg.id, oneLine(msg.err.Error()))
			return m, nil
		}
		m.notice = fmt.Sprintf("Killed thread %d", msg.id)
		return m.startFetch()

	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		if m.input != inputNone {
			return m.updateInput(msg)
		}
		m.notice = ""
		switch m.mode {
		case viewHelp:
			m.mode = m.helpReturn
			return m, nil
		case viewDetail:
			return m.updateDetail(msg)
		case viewCommands:
			return m.updateCommands(msg)
		default:
			return m.updateThreads(msg)
		}
	}
	return m, nil
}

// updateShared handles the keys that work in every main view.
func (m Model) updateShared(key string) (Model, tea.Cmd, bool) {
	switch key {
	case "q":
		return m, tea.Quit, true
	case "?":
		m.helpReturn, m.mode = m.mode, viewHelp
		return m, nil, true
	case "p":
		m.paused = !m.paused
		return m, nil, true
	case "s":
		m.input, m.inputText = inputDelay, ""
		return m, nil, true
	case "space", " ", "r":
		m, cmd := m.startFetch()
		return m, cmd, true
	}
	return m, nil, false
}

func (m Model) updateThreads(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m, cmd, ok := m.updateShared(key); ok {
		return m, cmd
	}
	switch key {
	case "up":
		m.moveSelection(-1)
	case "down":
		m.moveSelection(1)
	case "pgup":
		m.moveSelection(-m.listHeight())
	case "pgdown":
		m.moveSelection(m.listHeight())
	case "home":
		m.moveSelection(-len(m.visible))
	case "end":
		m.moveSelection(len(m.visible))
	case "i":
		m.filter.HideIdle = !m.filter.HideIdle
		m.rebuild()
	case "o":
		m.reverse = !m.reverse
		m.rebuild()
	case "tab":
		m.sortKey = m.sortKey.Next()
		m.rebuild()
	case "u":
		m.input, m.inputText = inputUser, m.filter.User
	case "d":
		m.input, m.inputText = inputDB, m.filter.DB
	case "h":
		m.input, m.inputText = inputHost, m.filter.Host
	case "F":
		m.filter.User, m.filter.DB, m.filter.Host = "", "", ""
		m.rebuild()
	case "c":
		m.mode, m.cmdOffset = viewCommands, 0
		return m.startFetch()
	case "k":
		if m.viewOnly {
			m.notice = killOffNotice
		} else if t, ok := m.current(); ok {
			m.input, m.killID = inputKill, t.ID
		}
	case "enter", "f":
		return m.openDetail(false)
	case "e":
		if m.viewOnly {
			m.notice = explainOffNotice
			return m, nil
		}
		return m.openDetail(true)
	}
	return m, nil
}

func (m Model) updateCommands(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m, cmd, ok := m.updateShared(key); ok {
		return m, cmd
	}
	switch key {
	case "t", "esc", "c":
		m.mode = viewThreads
		return m.startFetch()
	case "up":
		if m.cmdOffset > 0 {
			m.cmdOffset--
		}
	case "down":
		m.cmdOffset++
	case "pgup":
		m.cmdOffset = max(0, m.cmdOffset-m.listHeight())
	case "pgdown":
		m.cmdOffset += m.listHeight()
	}
	return m, nil
}

func (m Model) updateDetail(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "t", "q", "enter":
		m.mode = viewThreads
	case "up":
		if m.detail.scroll > 0 {
			m.detail.scroll--
		}
	case "down":
		m.detail.scroll++
	case "pgup":
		m.detail.scroll = max(0, m.detail.scroll-m.listHeight())
	case "pgdown":
		m.detail.scroll += m.listHeight()
	case "e":
		if m.viewOnly {
			m.notice = explainOffNotice
			return m, nil
		}
		return m.explain()
	case "k":
		if m.viewOnly {
			m.notice = killOffNotice
		} else {
			m.input, m.killID = inputKill, m.detail.thread.ID
		}
	case "?":
		m.helpReturn, m.mode = m.mode, viewHelp
	}
	return m, nil
}

// openDetail shows the selected thread and loads its full statement text.
func (m Model) openDetail(thenExplain bool) (tea.Model, tea.Cmd) {
	t, ok := m.current()
	if !ok {
		return m, nil
	}
	m.mode = viewDetail
	m.detail = detailState{thread: t, loading: true}
	src, id := m.src, t.ID
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
		defer cancel()
		query, err := src.FullQuery(ctx, id)
		return queryMsg{id: id, query: query, err: err, thenExplain: thenExplain}
	}
}

// explain asks the server for the plan of the statement on screen.
func (m Model) explain() (tea.Model, tea.Cmd) {
	if m.detail.loading || m.detail.explaining {
		return m, nil
	}
	m.detail.plan, m.detail.explainErr = nil, nil
	if m.detail.query == "" {
		m.detail.nothing = true
		return m, nil
	}
	m.detail.explaining = true
	src, t, query := m.src, m.detail.thread, m.detail.query
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
		defer cancel()
		plan, err := src.Explain(ctx, t.DB, query)
		return explainMsg{id: t.ID, plan: plan, err: err}
	}
}

func (m Model) updateInput(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m.input == inputKill {
		id := m.killID
		m.input = inputNone
		if key != "y" && key != "Y" {
			m.notice = "Kill cancelled"
			return m, nil
		}
		src := m.src
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
			defer cancel()
			return killMsg{id: id, err: src.Kill(ctx, id)}
		}
	}

	switch key {
	case "esc":
		m.input = inputNone
		return m, nil
	case "backspace":
		if r := []rune(m.inputText); len(r) > 0 {
			m.inputText = string(r[:len(r)-1])
		}
		return m, nil
	case "enter":
		return m.submitInput()
	}
	if text := msg.Key().Text; text != "" {
		m.inputText += text
	}
	return m, nil
}

func (m Model) submitInput() (tea.Model, tea.Cmd) {
	mode, text := m.input, m.inputText
	m.input = inputNone
	switch mode {
	case inputUser:
		m.filter.User = text
	case inputDB:
		m.filter.DB = text
	case inputHost:
		m.filter.Host = text
	case inputDelay:
		secs, err := strconv.ParseFloat(text, 64)
		delay := time.Duration(secs * float64(time.Second))
		if err != nil || delay < config.MinDelay {
			m.notice = fmt.Sprintf("Delay must be at least %v", config.MinDelay)
			return m, nil
		}
		m.delay = delay
		m.tickGen++
		m.notice = fmt.Sprintf("Refreshing every %v", delay)
		return m, m.newTick(m.delay, m.tickGen)
	}
	m.rebuild()
	return m, nil
}

// rebuild re-applies the filter and sort, keeping the selection on the same
// thread where possible.
func (m *Model) rebuild() {
	m.visible = m.filter.Apply(m.threads)
	proc.Sort(m.visible, m.sortKey, m.reverse)
	for i, t := range m.visible {
		if t.ID == m.selectedID {
			m.selected = i
			m.clampSelection()
			return
		}
	}
	m.clampSelection()
}

// clampSelection keeps the selection valid and inside the scrolled window.
func (m *Model) clampSelection() {
	if len(m.visible) == 0 {
		m.selected, m.selectedID, m.offset = 0, 0, 0
		return
	}
	m.selected = min(max(m.selected, 0), len(m.visible)-1)
	m.selectedID = m.visible[m.selected].ID
	rows := m.listHeight()
	if m.selected < m.offset {
		m.offset = m.selected
	}
	if m.selected >= m.offset+rows {
		m.offset = m.selected - rows + 1
	}
	m.offset = min(max(m.offset, 0), max(0, len(m.visible)-rows))
}

func (m *Model) moveSelection(by int) {
	m.selected += by
	m.clampSelection()
}

func (m Model) current() (proc.Thread, bool) {
	if m.selected < 0 || m.selected >= len(m.visible) {
		return proc.Thread{}, false
	}
	return m.visible[m.selected], true
}
