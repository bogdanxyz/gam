// Package tui is the Bubble Tea view over core.Engine.
package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"gam/internal/auth"
	"gam/internal/core"
	"gam/internal/gitstore"
	"gam/internal/hosts"
)

// ---- state ----------------------------------------------------------------

type rowKind int

const (
	acctRow rowKind = iota
	repoRow
	branchRow
)

type row struct {
	kind    rowKind
	acctID  string
	repoKey string
	branch  string
}

type acctState struct {
	collapsed bool
	loading   bool
	err       error
}

type repoState struct {
	expanded bool
	loading  bool
	loaded   bool
	branches []core.BranchStatus
	err      error // fetching the repo itself failed
	warn     error // mirror or local clone failed
}

type modalKind int

const (
	noModal modalKind = iota
	confirmModal
	chooseModal
	helpModal
	errorModal
	detailsModal
	inputModal
	settingsModal
)

// op is anything the user confirms and gam then runs: a push, a sync batch,
// creating a mirror, deleting a branch...
type op struct {
	title  string   // headline in the confirm dialog / choice list
	lines  []string // details
	danger bool     // drawn in red, needs an explicit y
	run    func(ctx context.Context) (string, error)
	touch  []hosts.Repo
}

type mark struct {
	repo   hosts.Repo
	branch string
}

// Model is the root Bubble Tea model.
type Model struct {
	e      *core.Engine
	ctx    context.Context
	cancel context.CancelFunc

	accts map[string]*acctState
	repos map[string]*repoState
	rows  []row

	cursor, offset int
	width, height  int
	showHidden     bool

	filter    textinput.Model
	filtering bool

	mark      *mark
	modal     modalKind
	choices   []*op
	confirm   *op
	errText   string
	details   []string // lines of the details modal
	detailTop int
	input     textinput.Model
	inputFor  *mark  // branch the new-branch prompt starts from
	inputKind string // what the text prompt edits: branch | clonedir | scanroots
	setCur    int    // selected line in the settings screen
	onlyDirty bool   // "!" — show only repos that need attention

	status    string
	statusBad bool
	busy      int
	spin      spinner.Model
}

// New builds the model. The engine should already have LoadCache'd.
func New(e *core.Engine) Model {
	ctx, cancel := context.WithCancel(context.Background())
	ti := textinput.New()
	ti.Prompt = "/"
	ti.Placeholder = "filter repos and branches"
	sp := spinner.New()
	sp.Spinner = spinner.MiniDot
	in := textinput.New()
	in.Prompt = "new branch: "
	in.CharLimit = 200
	m := Model{e: e, ctx: ctx, cancel: cancel, accts: map[string]*acctState{}, repos: map[string]*repoState{},
		filter: ti, input: in, spin: sp, width: 100, height: 30}
	for _, a := range e.Accounts() {
		m.accts[a.ID] = &acctState{loading: true}
	}
	m.showHidden = e.Cfg.ShowHidden
	m.rebuild()
	return m
}

// ---- messages and commands ------------------------------------------------

type reposMsg struct {
	acctID string
	err    error
}
type scanMsg struct{ err error }
type branchesMsg struct {
	key      string
	branches []core.BranchStatus
	err      error
	warn     error
	fetched  bool // true when this came from a network fetch, not the cache
}
type planMsg struct {
	ops []*op
	err error
}
type execMsg struct {
	op  *op
	msg string
	err error
}
type detailsMsg struct {
	lines []string
	err   error
}
type infoMsg struct {
	text string
	err  error
}

func (m Model) refreshRepos(id string) tea.Cmd {
	return func() tea.Msg { return reposMsg{acctID: id, err: m.e.RefreshRepos(m.ctx, id)} }
}

func (m Model) scan() tea.Cmd {
	return func() tea.Msg { return scanMsg{err: m.e.ScanLocal()} }
}

func (m Model) cachedBranches(r hosts.Repo) tea.Cmd {
	return func() tea.Msg {
		bs, err := m.e.Branches(m.ctx, r)
		return branchesMsg{key: r.Key, branches: bs, err: err}
	}
}

func (m Model) fetch(r hosts.Repo) tea.Cmd {
	return func() tea.Msg {
		msg := branchesMsg{key: r.Key, fetched: true}
		var fe *core.FetchError
		if err := m.e.Fetch(m.ctx, r); errors.As(err, &fe) {
			msg.err, msg.warn = fe.Main, fe.Side
		} else if err != nil {
			msg.err = err
		}
		bs, err := m.e.Branches(m.ctx, r)
		if err != nil && msg.err == nil {
			msg.err = err
		}
		msg.branches = bs
		return msg
	}
}

// Init starts the background refresh of every account and the clone scan.
func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.spin.Tick, m.scan()}
	for _, a := range m.e.Accounts() {
		cmds = append(cmds, m.refreshRepos(a.ID))
	}
	return tea.Batch(cmds...)
}

// ---- update ---------------------------------------------------------------

// Update handles messages.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clampScroll()
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case reposMsg:
		if msg.err != nil {
			m.e.Logf("%s: listing repos: %v", msg.acctID, msg.err)
		}
		st := m.acct(msg.acctID)
		st.loading, st.err = false, msg.err
		var cmds []tea.Cmd
		// Load cached branches for every repo: cheap, and gives repo summaries.
		// With fetch_on_start, fetch each repo for live status instead.
		for _, r := range m.e.Repos(msg.acctID) {
			rs := m.repo(r.Key)
			switch {
			case m.e.Cfg.FetchOnStart && !m.e.Fresh(r) && !rs.loading && m.visible(r):
				rs.loading = true
				cmds = append(cmds, m.fetch(r))
			case !rs.loaded:
				cmds = append(cmds, m.cachedBranches(r))
			}
		}
		m.rebuild()
		return m, tea.Batch(cmds...)

	case scanMsg:
		if msg.err != nil {
			m.setStatus("scanning local clones failed: "+msg.err.Error(), true)
		}
		m.rebuild()
		return m, nil

	case branchesMsg:
		if msg.err != nil {
			m.e.Logf("%s: %v", msg.key, msg.err)
		}
		if msg.warn != nil {
			m.e.Logf("%s (mirror/clone): %v", msg.key, msg.warn)
		}
		rs := m.repo(msg.key)
		rs.branches, rs.loaded = msg.branches, true
		if msg.fetched {
			rs.err, rs.warn, rs.loading = msg.err, msg.warn, false
		} else if msg.err != nil {
			rs.err = msg.err
		}
		if !m.anyLoading() && (strings.HasPrefix(m.status, "fetching") || strings.HasPrefix(m.status, "refreshing")) {
			m.setStatus("✓ up to date", false)
		}
		m.rebuild()
		return m, nil

	case planMsg:
		m.busy--
		if msg.err != nil {
			m.setStatus(msg.err.Error(), true)
			return m, nil
		}
		m.setStatus("", false)
		if len(msg.ops) == 1 {
			m.confirm, m.modal = msg.ops[0], confirmModal
		} else {
			m.choices, m.modal = msg.ops, chooseModal
		}
		return m, nil

	case execMsg:
		m.busy--
		var cmds []tea.Cmd
		for _, r := range msg.op.touch {
			cmds = append(cmds, m.cachedBranches(r))
		}
		if msg.err != nil {
			m.e.Logf("action %q failed: %v", msg.op.title, msg.err)
			m.setStatus("✗ "+msg.err.Error(), true)
		} else {
			m.e.Logf("done: %s", msg.msg)
			m.setStatus("✓ "+msg.msg, false)
			m.mark = nil
		}
		m.rebuild()
		return m, tea.Batch(cmds...)

	case detailsMsg:
		m.busy--
		if msg.err != nil {
			m.setStatus(msg.err.Error(), true)
			return m, nil
		}
		m.setStatus("", false)
		m.details, m.detailTop, m.modal = msg.lines, 0, detailsModal
		return m, nil

	case infoMsg:
		m.busy--
		if msg.err != nil {
			m.setStatus("✗ "+msg.err.Error(), true)
		} else {
			m.setStatus(msg.text, false)
		}
		return m, nil

	case tea.KeyMsg:
		return m.key(msg)

	}
	return m, nil
}

func (m *Model) setStatus(s string, bad bool) { m.status, m.statusBad = s, bad }

func (m *Model) acct(id string) *acctState {
	if m.accts[id] == nil {
		m.accts[id] = &acctState{}
	}
	return m.accts[id]
}

func (m *Model) repo(key string) *repoState {
	if m.repos[key] == nil {
		m.repos[key] = &repoState{}
	}
	return m.repos[key]
}

func (m Model) key(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if k.String() == "ctrl+c" {
		m.cancel()
		return m, tea.Quit
	}
	switch m.modal {
	case helpModal, errorModal:
		m.modal = noModal
		return m, nil
	case detailsModal:
		switch k.String() {
		case "up", "k":
			if m.detailTop > 0 {
				m.detailTop--
			}
		case "down", "j":
			if m.detailTop < len(m.details)-1 {
				m.detailTop++
			}
		case "pgdown", " ":
			m.detailTop = min(m.detailTop+m.viewHeight()/2, max(len(m.details)-1, 0))
		case "pgup":
			m.detailTop = max(m.detailTop-m.viewHeight()/2, 0)
		default:
			m.modal = noModal
		}
		return m, nil
	case inputModal:
		switch k.String() {
		case "esc":
			m.modal = noModal
			m.setStatus("cancelled", false)
			return m, nil
		case "enter":
			m.modal = noModal
			if m.inputKind != "branch" {
				return m.saveSettingInput()
			}
			name := strings.TrimSpace(m.input.Value())
			from := *m.inputFor
			m.busy++
			m.setStatus("creating "+name+"…", false)
			o := &op{touch: []hosts.Repo{from.repo}}
			return m, func() tea.Msg {
				err := m.e.CreateBranch(m.ctx, from.repo, from.branch, name)
				return execMsg{op: o, msg: "created " + from.repo.Key + "@" + name + " from " + from.branch, err: err}
			}
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(k)
		return m, cmd
	case settingsModal:
		return m.settingsKey(k)
	case confirmModal:
		m.modal = noModal
		if k.String() == "y" || k.String() == "Y" {
			o := m.confirm
			m.busy++
			m.setStatus("working… "+o.title, false)
			return m, func() tea.Msg {
				msg, err := o.run(m.ctx)
				return execMsg{op: o, msg: msg, err: err}
			}
		}
		m.setStatus("cancelled", false)
		return m, nil
	case chooseModal:
		s := k.String()
		if len(s) == 1 && s[0] >= '1' && s[0] <= '9' && int(s[0]-'1') < len(m.choices) {
			m.confirm, m.modal = m.choices[s[0]-'1'], confirmModal
			return m, nil
		}
		m.modal = noModal
		m.setStatus("cancelled", false)
		return m, nil
	}

	if m.filtering {
		switch k.String() {
		case "enter":
			m.filtering = false
			m.filter.Blur()
		case "esc":
			m.filtering = false
			m.filter.Blur()
			m.filter.SetValue("")
		default:
			var cmd tea.Cmd
			m.filter, cmd = m.filter.Update(k)
			m.rebuild()
			return m, cmd
		}
		m.rebuild()
		return m, nil
	}

	switch k.String() {
	case "q":
		m.cancel()
		return m, tea.Quit
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup":
		m.move(-m.viewHeight())
	case "pgdown":
		m.move(m.viewHeight())
	case "home", "g":
		m.move(-len(m.rows))
	case "end", "G":
		m.move(len(m.rows))
	case "enter", " ", "right", "l":
		return m.toggle(true)
	case "left", "h":
		return m.collapseOrParent()
	case "/":
		m.filtering = true
		m.filter.Focus()
		return m, textinput.Blink
	case ".":
		m.showHidden = !m.showHidden
		m.rebuild()
		if m.showHidden {
			m.setStatus("showing archived repos and forks", false)
		} else {
			m.setStatus("hiding archived repos and forks", false)
		}
	case "esc":
		switch {
		case m.mark != nil:
			m.mark = nil
			m.setStatus("mark cleared", false)
		case m.filter.Value() != "":
			m.filter.SetValue("")
			m.rebuild()
		}
	case "?":
		m.modal = helpModal
	case "e":
		if s := m.errorOf(m.current()); s != "" {
			m.errText, m.modal = s, errorModal
		} else {
			m.setStatus("no error on this row", false)
		}
	case "r":
		return m.refreshCurrent()
	case "R":
		return m.refreshAll()
	case "p":
		return m.push()
	case "m":
		return m.merge()
	case "s":
		return m.sync()
	case "M":
		return m.createMirror()
	case "c":
		return m.clone()
	case "u":
		return m.pull()
	case "o":
		return m.openWeb()
	case "y":
		return m.copyURL()
	case "d":
		return m.showDetails()
	case "D":
		return m.deleteBranch()
	case "b":
		return m.newBranch()
	case "F":
		return m.fetchAll()
	case "v":
		return m.toggleVisibility()
	case "S":
		m.modal, m.setCur = settingsModal, 0
		return m, nil
	case "!":
		m.onlyDirty = !m.onlyDirty
		m.rebuild()
		if m.onlyDirty {
			m.setStatus("showing only repos that need attention (press F to fetch everything first)", false)
		} else {
			m.setStatus("showing all repos", false)
		}
	}
	return m, nil
}

func (m *Model) current() (row, bool) {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return row{}, false
	}
	return m.rows[m.cursor], true
}

func (m *Model) move(d int) {
	m.cursor += d
	if m.cursor >= len(m.rows) {
		m.cursor = len(m.rows) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	m.clampScroll()
}

func (m *Model) viewHeight() int {
	h := m.height - 2 - len(m.hintLines()) // header, status line, hotkey legend
	if h < 1 {
		h = 1
	}
	return h
}

func (m *Model) clampScroll() {
	vh := m.viewHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+vh {
		m.offset = m.cursor - vh + 1
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

func (m Model) toggle(open bool) (tea.Model, tea.Cmd) {
	cur, ok := m.current()
	if !ok {
		return m, nil
	}
	switch cur.kind {
	case acctRow:
		st := m.acct(cur.acctID)
		st.collapsed = !st.collapsed
	case repoRow:
		rs := m.repo(cur.repoKey)
		rs.expanded = !rs.expanded
		if rs.expanded {
			r, ok := m.e.Repo(cur.repoKey)
			if !ok {
				break
			}
			m.rebuild()
			return m, m.expandCmds(r, rs)
		}
	}
	m.rebuild()
	return m, nil
}

// expandCmds shows cached branches now and fetches fresh ones in the background.
func (m Model) expandCmds(r hosts.Repo, rs *repoState) tea.Cmd {
	cmds := []tea.Cmd{}
	if !rs.loaded {
		cmds = append(cmds, m.cachedBranches(r))
	}
	if !m.e.Fresh(r) && !rs.loading {
		rs.loading = true
		cmds = append(cmds, m.fetch(r))
	}
	return tea.Batch(cmds...)
}

func (m Model) collapseOrParent() (tea.Model, tea.Cmd) {
	cur, ok := m.current()
	if !ok {
		return m, nil
	}
	switch {
	case cur.kind == repoRow && m.repo(cur.repoKey).expanded:
		m.repo(cur.repoKey).expanded = false
	case cur.kind == acctRow && !m.acct(cur.acctID).collapsed:
		m.acct(cur.acctID).collapsed = true
	default:
		parent := acctRow
		if cur.kind == branchRow {
			parent = repoRow
		}
		for i := m.cursor - 1; i >= 0; i-- {
			if m.rows[i].kind == parent {
				m.cursor = i
				break
			}
		}
	}
	m.rebuild()
	return m, nil
}

func (m Model) refreshCurrent() (tea.Model, tea.Cmd) {
	cur, ok := m.current()
	if !ok {
		return m, nil
	}
	if cur.kind == acctRow {
		m.acct(cur.acctID).loading = true
		m.setStatus("refreshing "+cur.acctID, false)
		return m, m.refreshRepos(cur.acctID)
	}
	r, ok := m.e.Repo(cur.repoKey)
	if !ok {
		return m, nil
	}
	m.repo(r.Key).loading = true
	m.setStatus("fetching "+r.Key, false)
	return m, m.fetch(r)
}

func (m Model) refreshAll() (tea.Model, tea.Cmd) {
	cmds := []tea.Cmd{m.scan()}
	for _, a := range m.e.Accounts() {
		m.acct(a.ID).loading = true
		cmds = append(cmds, m.refreshRepos(a.ID))
	}
	for key, rs := range m.repos {
		if rs.expanded {
			if r, ok := m.e.Repo(key); ok {
				rs.loading = true
				cmds = append(cmds, m.fetch(r))
			}
		}
	}
	m.setStatus("refreshing everything", false)
	return m, tea.Batch(cmds...)
}

func (m Model) branchAtCursor() (hosts.Repo, string, bool) {
	cur, ok := m.current()
	if !ok || cur.kind != branchRow {
		return hosts.Repo{}, "", false
	}
	r, ok := m.e.Repo(cur.repoKey)
	return r, cur.branch, ok
}

func (m Model) push() (tea.Model, tea.Cmd) {
	r, b, ok := m.branchAtCursor()
	if !ok {
		m.setStatus("select a branch to push", true)
		return m, nil
	}
	m.busy++
	m.setStatus("checking "+r.Key+"@"+b+"…", false)
	return m, func() tea.Msg {
		acts, err := m.e.PlanPush(m.ctx, r, b)
		ops := make([]*op, len(acts))
		for i, a := range acts {
			ops[i] = m.actionOp(a)
		}
		return planMsg{ops: ops, err: err}
	}
}

func (m Model) merge() (tea.Model, tea.Cmd) {
	r, b, ok := m.branchAtCursor()
	if !ok {
		m.setStatus("select a branch: m marks the source, then m on the target", true)
		return m, nil
	}
	if m.mark == nil {
		m.mark = &mark{repo: r, branch: b}
		m.setStatus("", false)
		return m, nil
	}
	if m.mark.repo.Key == r.Key && m.mark.branch == b {
		m.mark = nil
		m.setStatus("mark cleared", false)
		return m, nil
	}
	src := *m.mark
	m.busy++
	m.setStatus("checking "+src.repo.Key+"@"+src.branch+" → "+r.Key+"@"+b+"…", false)
	return m, func() tea.Msg {
		act, err := m.e.PlanMerge(m.ctx, src.repo, src.branch, r, b)
		if err != nil {
			return planMsg{err: err}
		}
		return planMsg{ops: []*op{m.actionOp(act)}}
	}
}

func (m Model) errorOf(cur row, ok bool) string {
	if !ok {
		return ""
	}
	switch cur.kind {
	case acctRow:
		if err := m.acct(cur.acctID).err; err != nil {
			return cur.acctID + "\n\n" + explain(err, cur.acctID)
		}
	default:
		rs := m.repo(cur.repoKey)
		var parts []string
		if rs.err != nil {
			parts = append(parts, rs.err.Error())
		}
		if rs.warn != nil {
			parts = append(parts, rs.warn.Error())
		}
		if len(parts) > 0 {
			return cur.repoKey + "\n\n" + strings.Join(parts, "\n\n")
		}
	}
	return ""
}

func explain(err error, acctID string) string {
	if errors.Is(err, auth.ErrReloginNeeded) || errors.Is(err, hosts.ErrUnauthorized) {
		kind := "github"
		if strings.Contains(acctID, "gitlab") {
			kind = "gitlab"
		}
		return err.Error() + "\n\nRun:  gam login " + kind
	}
	return err.Error()
}

// ---- tree -----------------------------------------------------------------

func (m *Model) visible(r hosts.Repo) bool {
	return m.showHidden || (!r.Archived && !r.Fork)
}

// rebuild recomputes the flattened row list, keeping the cursor on the same item.
func (m *Model) rebuild() {
	var keep row
	if cur, ok := m.current(); ok {
		keep = cur
	}
	q := strings.ToLower(strings.TrimSpace(m.filter.Value()))
	var rows []row
	for _, a := range m.e.Accounts() {
		rows = append(rows, row{kind: acctRow, acctID: a.ID})
		if m.acct(a.ID).collapsed {
			continue
		}
		for _, r := range m.e.Repos(a.ID) {
			if !m.visible(r) {
				continue
			}
			rs := m.repos[r.Key]
			if m.onlyDirty && !needsAttention(rs) {
				continue
			}
			var branches []core.BranchStatus
			if rs != nil {
				branches = rs.branches
			}
			nameHit := q == "" || strings.Contains(strings.ToLower(r.Path), q)
			var hits []core.BranchStatus
			if !nameHit {
				for _, b := range branches {
					if strings.Contains(strings.ToLower(b.Name), q) {
						hits = append(hits, b)
					}
				}
				if len(hits) == 0 {
					continue
				}
			}
			rows = append(rows, row{kind: repoRow, acctID: a.ID, repoKey: r.Key})
			show := branches
			if !nameHit {
				show = hits // force-open on branch matches
			} else if rs == nil || !rs.expanded {
				continue
			}
			for _, b := range show {
				rows = append(rows, row{kind: branchRow, acctID: a.ID, repoKey: r.Key, branch: b.Name})
			}
		}
	}
	m.rows = rows
	for i, r := range rows {
		if r == keep {
			m.cursor = i
			m.clampScroll()
			return
		}
	}
	m.move(0)
}

// ---- view -----------------------------------------------------------------

var (
	stAcct   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	stRepo   = lipgloss.NewStyle().Bold(true)
	stDim    = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	stOK     = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	stWarn   = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	stBad    = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	stNew    = lipgloss.NewStyle().Foreground(lipgloss.Color("14"))
	stCursor = lipgloss.NewStyle().Reverse(true)
	stMark   = lipgloss.NewStyle().Foreground(lipgloss.Color("13")).Bold(true)
	stTitle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("13"))
	stModal  = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(1, 2).BorderForeground(lipgloss.Color("13"))
)

// View renders the screen.
func (m Model) View() string {
	if m.modal != noModal {
		leg := m.legend()
		h := m.height - strings.Count(leg, "\n") - 1
		return lipgloss.Place(m.width, h, lipgloss.Center, lipgloss.Center, m.modalView()) + "\n" + leg
	}
	var b strings.Builder
	head := stTitle.Render("gam") + stDim.Render(fmt.Sprintf("  %d account(s)", len(m.e.Accounts())))
	if m.busy > 0 || m.anyLoading() {
		head += " " + m.spin.View()
	}
	if m.showHidden {
		head += stDim.Render("  [showing hidden]")
	}
	if m.onlyDirty {
		head += stWarn.Render("  [only needing attention]")
	}
	head += stDim.Render("   ? help")
	b.WriteString(ansi.Truncate(head, m.width, "…") + "\n")

	vh := m.viewHeight()
	for i := m.offset; i < len(m.rows) && i < m.offset+vh; i++ {
		line := m.renderRow(m.rows[i])
		line = ansi.Truncate(line, m.width, "…")
		if i == m.cursor {
			line = stCursor.Render(padRight(ansi.Strip(line), m.width))
		}
		b.WriteString(line + "\n")
	}
	for i := len(m.rows) - m.offset; i < vh; i++ {
		b.WriteString("\n")
	}
	b.WriteString(ansi.Truncate(m.footer(), m.width, "…") + "\n")
	b.WriteString(m.legend())
	return b.String()
}

func (m Model) attentionCount(acctID string) int {
	n := 0
	for _, r := range m.e.Repos(acctID) {
		if m.visible(r) && needsAttention(m.repos[r.Key]) {
			n++
		}
	}
	return n
}

func (m Model) anyLoading() bool {
	for _, a := range m.accts {
		if a.loading {
			return true
		}
	}
	for _, r := range m.repos {
		if r.loading {
			return true
		}
	}
	return false
}

func padRight(s string, w int) string {
	if n := ansi.StringWidth(s); n < w {
		return s + strings.Repeat(" ", w-n)
	}
	return s
}

func (m Model) footer() string {
	switch {
	case m.filtering:
		return m.filter.View()
	case m.status != "":
		if m.statusBad {
			return stBad.Render(m.status)
		}
		return m.status
	case m.mark != nil:
		return stMark.Render("◆ "+m.mark.repo.Key+"@"+m.mark.branch) + " marked — move to the target branch and press m (esc cancels)"
	case m.filter.Value() != "":
		return stDim.Render("filter: " + m.filter.Value() + "  (esc clears)")
	}
	return stDim.Render("↑↓ move · keys for the selected row are listed below")
}

func (m Model) renderRow(r row) string {
	switch r.kind {
	case acctRow:
		st := m.acct(r.acctID)
		arrow := "▾"
		if st.collapsed {
			arrow = "▸"
		}
		s := stAcct.Render(arrow + " " + r.acctID)
		n := 0
		for _, rp := range m.e.Repos(r.acctID) {
			if m.visible(rp) {
				n++
			}
		}
		s += stDim.Render(fmt.Sprintf("  %d %s", n, plural(n, "repo", "repos")))
		if k := m.attentionCount(r.acctID); k > 0 {
			s += stWarn.Render(fmt.Sprintf("  · %d need attention", k))
		}
		switch {
		case st.err != nil && (errors.Is(st.err, auth.ErrReloginNeeded) || errors.Is(st.err, hosts.ErrUnauthorized)):
			s += "  " + stBad.Render("✗ re-login needed (e)")
		case st.err != nil:
			s += "  " + stBad.Render("✗ (e)")
		case st.loading:
			s += " " + m.spin.View()
		}
		return s
	case repoRow:
		return m.renderRepo(r)
	}
	return m.renderBranch(r)
}

func (m Model) renderRepo(r row) string {
	rp, _ := m.e.Repo(r.repoKey)
	rs := m.repo(r.repoKey)
	arrow := "▸"
	if rs.expanded || (m.filter.Value() != "" && !strings.Contains(strings.ToLower(rp.Path), strings.ToLower(m.filter.Value()))) {
		arrow = "▾"
	}
	s := "  " + arrow + " " + stRepo.Render(rp.Path)
	if rp.Private {
		s += stDim.Render(" private")
	} else {
		s += stWarn.Render(" public")
	}
	if rp.Archived {
		s += stDim.Render(" [archived]")
	}
	if rp.Fork {
		s += stDim.Render(" [fork]")
	}
	if mir, ok := m.e.Mirror(rp); ok {
		s += stDim.Render("  ⇄ " + mir.Key)
	}
	if cl := m.e.Clones(rp); len(cl) > 0 {
		s += stDim.Render("  L " + tildify(cl[0].Path))
		if len(cl) > 1 {
			s += stWarn.Render(fmt.Sprintf(" (%d clones)", len(cl)))
		}
	}
	if out, div := summaryOf(rs); div > 0 {
		s += "  " + stBad.Render(fmt.Sprintf("≠%d", out))
	} else if out > 0 {
		s += "  " + stWarn.Render(fmt.Sprintf("≠%d", out))
	}
	switch {
	case rs.loading:
		s += " " + m.spin.View()
	case rs.err != nil:
		s += "  " + stBad.Render("✗ (e)")
	case rs.warn != nil:
		s += "  " + stWarn.Render("! (e)")
	}
	return s
}

func (m Model) renderBranch(r row) string {
	rs := m.repo(r.repoKey)
	rp, _ := m.e.Repo(r.repoKey)
	var bs core.BranchStatus
	width := 0
	for _, b := range rs.branches {
		if b.Name == r.branch {
			bs = b
		}
		if l := ansi.StringWidth(b.Name); l > width {
			width = l
		}
	}
	if width > 40 {
		width = 40
	}
	marker := "  "
	if m.mark != nil && m.mark.repo.Key == r.repoKey && m.mark.branch == r.branch {
		marker = stMark.Render("◆ ")
	}
	name := bs.Name
	if ansi.StringWidth(name) > width {
		name = ansi.Truncate(name, width, "…")
	}
	nameStyle := lipgloss.NewStyle()
	if bs.Default {
		nameStyle = nameStyle.Bold(true)
	}
	fresh := m.e.Fresh(rp)
	s := "      " + marker + nameStyle.Render(padRight(name, width)) +
		stDim.Render("  "+shortSHA(bs.SHA)+"  "+padRight(age(bs.Time), 4)) +
		"  ⇄ " + padRight(badge(bs.Mirror, fresh), 6) +
		"  L " + badge(bs.Local, fresh)
	return s
}

func badge(b core.Badge, fresh bool) string {
	if !b.Has {
		return stDim.Render("—")
	}
	var txt string
	var st lipgloss.Style
	switch b.Rel.Kind {
	case gitstore.Same:
		txt, st = "✓", stOK
	case gitstore.Ahead:
		txt, st = fmt.Sprintf("↑%d", b.Rel.Ahead), stWarn
	case gitstore.Behind:
		txt, st = fmt.Sprintf("↓%d", b.Rel.Behind), stWarn
	case gitstore.Diverged:
		txt, st = fmt.Sprintf("⚠%d/%d", b.Rel.Ahead, b.Rel.Behind), stBad
	case gitstore.OtherMissing, gitstore.SelfMissing:
		txt, st = "+", stNew
	default:
		txt, st = "—", stDim
	}
	if !fresh {
		st = stDim
	}
	return st.Render(txt)
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

func age(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%dmo", int(d.Hours()/24/30))
	}
	return fmt.Sprintf("%dy", int(d.Hours()/24/365))
}

func tildify(p string) string {
	if h := homeDir(); h != "" && strings.HasPrefix(p, h) {
		return "~" + strings.TrimPrefix(p, h)
	}
	return p
}

func (m Model) modalView() string {
	w := m.width - 8
	if w > 100 {
		w = 100
	}
	if w < 30 {
		w = 30
	}
	box := stModal.Width(w)
	switch m.modal {
	case confirmModal:
		o := m.confirm
		head := stTitle.Render("Confirm")
		if o.danger {
			head = stBad.Render("Confirm — destructive")
			box = box.BorderForeground(lipgloss.Color("9"))
		}
		lines := []string{head, "", stRepo.Render(o.title)}
		if len(o.lines) > 0 {
			lines = append(lines, "")
			lines = append(lines, o.lines...)
		}
		lines = append(lines, "", "Proceed? "+stRepo.Render("[y/N]"))
		return box.Render(strings.Join(lines, "\n"))
	case chooseModal:
		lines := []string{stTitle.Render("Choose one"), ""}
		for i, o := range m.choices {
			lines = append(lines, fmt.Sprintf("  %d  %s", i+1, o.title))
		}
		lines = append(lines, "", stDim.Render("press a number, any other key cancels"))
		return box.Render(strings.Join(lines, "\n"))
	case errorModal:
		return box.BorderForeground(lipgloss.Color("9")).Render(stBad.Render("Error") + "\n\n" + m.errText + "\n\n" + stDim.Render("any key closes"))
	case detailsModal:
		h := m.height - 6
		if h < 5 {
			h = 5
		}
		end := m.detailTop + h
		if end > len(m.details) {
			end = len(m.details)
		}
		return box.Render(strings.Join(m.details[m.detailTop:end], "\n"))
	case settingsModal:
		return box.Render(m.settingsView())
	case inputModal:
		if m.inputKind != "branch" {
			return box.Render(stTitle.Render("Settings") + "\n\n" + m.input.View() + "\n\n" +
				stDim.Render("enter saves · esc cancels"))
		}
		return box.Render(stTitle.Render("New branch") + "\n\n" +
			"from " + stRepo.Render(m.inputFor.repo.Key+"@"+m.inputFor.branch) + "\n\n" +
			m.input.View() + "\n\n" + stDim.Render("enter creates it on the remote · esc cancels"))
	}
	return box.Render(helpText)
}

func orNew(s string) string {
	if s == "" {
		return "(new)"
	}
	return s
}

const helpText = `gam — keys

Move     ↑/↓ k/j  pgup/pgdn  g/G      enter/→ open   ←/h close / parent
View     /  filter    .  show archived & forks    !  only repos needing attention
         r  refresh row   R  refresh everything   F  fetch every repo
         d  branch details (commits that differ)  e  show error on row
         o  open in browser   y  copy clone URL   S  settings   ?  help   q  quit

Branch   p  push: update whichever copy is behind (mirror, or remote from your clone)
         u  pull: fast-forward your local clone from the remote
         m  mark source; m on another branch fast-forwards it (any repo, any host)
         b  new branch from this one    D  delete this remote branch
Repo     v  make private / public
         s  sync: bring every branch of repo and mirror level
         M  create a mirror on another account and push everything
         c  clone (HTTPS through gam — no SSH key needed)

Badges   ⇄ mirror   L local clone
  ✓ in sync   ↑n this side ahead   ↓n other side ahead
  ⚠a/b diverged (refused)   + missing there   — none
  ≠n on a repo: n branches need attention. Dimmed = not refreshed yet.

gam only fast-forwards. It never force-pushes.

any key closes`

func homeDir() string {
	h, _ := os.UserHomeDir()
	return h
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
