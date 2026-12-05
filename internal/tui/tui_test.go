package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"gam/internal/config"
	"gam/internal/core"
	"gam/internal/hosts"
	"gam/internal/testgit"
)

func TestMain(m *testing.M) {
	testgit.Isolate()
	os.Exit(m.Run())
}

type fakeClient struct {
	t     *testing.T
	acct  config.Account
	repos map[string][]hosts.Repo
	made  map[string]*testgit.Remote
}

func (f fakeClient) WhoAmI(context.Context) (string, error) { return "alice", nil }
func (f fakeClient) ListRepos(context.Context) ([]hosts.Repo, error) {
	return f.repos[f.acct.ID], nil
}
func (f fakeClient) SetPrivate(_ context.Context, r hosts.Repo, private bool) error {
	for i, x := range f.repos[f.acct.ID] {
		if x.Key == r.Key {
			f.repos[f.acct.ID][i].Private = private
		}
	}
	return nil
}
func (f fakeClient) CreateRepo(_ context.Context, n hosts.NewRepo) (hosts.Repo, error) {
	if f.made == nil {
		return hosts.Repo{}, errors.New("not supported in this fake")
	}
	r := testgit.New(f.t)
	rp := hosts.Repo{Key: f.acct.Host() + ":alice/" + n.Name, Path: "alice/" + n.Name, Name: n.Name,
		CloneURL: r.Bare, AccountID: f.acct.ID, Private: n.Private}
	f.repos[f.acct.ID] = append(f.repos[f.acct.ID], rp)
	f.made[rp.Key] = r
	return rp, nil
}

type fakeTokens struct{}

func (fakeTokens) Token(context.Context, config.Account) (string, error) { return "tok", nil }

var (
	ghAcct = config.Account{ID: "github.com/alice", Kind: config.KindGitHub, BaseURL: "https://github.com", User: "alice"}
	glAcct = config.Account{ID: "gitlab.com/alice", Kind: config.KindGitLab, BaseURL: "https://gitlab.com", User: "alice"}
	cbAcct = config.Account{ID: "codeberg.org/alice", Kind: config.KindGitea, BaseURL: "https://codeberg.org", User: "alice"}
)

// made collects repos created through the fake CreateRepo.
var made map[string]*testgit.Remote

func setup(t *testing.T) (*core.Engine, *testgit.Remote, *testgit.Remote) {
	t.Helper()
	gh := testgit.New(t)
	gh.Commit("main", "base")
	gl := testgit.CloneOf(t, gh)
	gh.Commit("main", "ahead on github")
	gh.Commit("feat", "feature")

	mk := func(a config.Account, r *testgit.Remote, archived bool) hosts.Repo {
		return hosts.Repo{Key: a.Host() + ":alice/foo", Path: "alice/foo", Name: "foo", CloneURL: r.Bare,
			DefaultBranch: "main", AccountID: a.ID, Archived: archived}
	}
	repos := map[string][]hosts.Repo{
		ghAcct.ID: {mk(ghAcct, gh, false)},
		glAcct.ID: {mk(glAcct, gl, false), {Key: "gitlab.com:alice/old", Path: "alice/old", Name: "old", Archived: true, AccountID: glAcct.ID}},
	}
	cfg := &config.Config{Accounts: []config.Account{ghAcct, glAcct, cbAcct}, ScanRoots: []string{filepath.Join(t.TempDir(), "none")},
		CloneDir: t.TempDir()}
	e := core.New(cfg, t.TempDir(), fakeTokens{})
	made = map[string]*testgit.Remote{}
	e.NewClient = func(a config.Account, _ hosts.TokenFunc) hosts.Client {
		return fakeClient{t: t, acct: a, repos: repos, made: made}
	}
	return e, gh, gl
}

// drain runs commands synchronously, feeding gam's own messages back in.
func drain(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	queue := []tea.Cmd{cmd}
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		switch msg := c().(type) {
		case tea.BatchMsg:
			queue = append(queue, msg...)
		case reposMsg, scanMsg, branchesMsg, planMsg, execMsg, detailsMsg, infoMsg:
			nm, next := m.Update(msg)
			m = nm.(Model)
			queue = append(queue, next)
		}
	}
	return m
}

func press(t *testing.T, m Model, keys ...string) Model {
	t.Helper()
	for _, k := range keys {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "down":
			msg = tea.KeyMsg{Type: tea.KeyDown}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		case "type:":
			continue
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		nm, cmd := m.Update(msg)
		m = drain(t, nm.(Model), cmd)
	}
	return m
}

func goTo(t *testing.T, m Model, kind rowKind, acct, branch string) Model {
	t.Helper()
	for i, r := range m.rows {
		if r.kind == kind && r.acctID == acct && r.branch == branch {
			m.cursor = i
			return m
		}
	}
	t.Fatalf("row %v %s %s not found in %+v", kind, acct, branch, m.rows)
	return m
}

func screen(m Model) string { return ansi.Strip(m.View()) }

func start(t *testing.T, e *core.Engine) Model {
	m := New(e)
	m.width, m.height = 140, 40
	return drain(t, m, m.Init())
}

func TestTreeShowsAccountsReposAndHidesArchived(t *testing.T) {
	e, _, _ := setup(t)
	m := start(t, e)
	s := screen(m)
	for _, want := range []string{"github.com/alice", "gitlab.com/alice", "alice/foo", "⇄ gitlab.com:alice/foo"} {
		if !strings.Contains(s, want) {
			t.Errorf("screen lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "alice/old") {
		t.Errorf("archived repo shown by default:\n%s", s)
	}
	m = press(t, m, ".")
	if !strings.Contains(screen(m), "alice/old") {
		t.Errorf(". did not reveal archived repo")
	}
}

func TestExpandShowsBadgesThenPushToMirror(t *testing.T) {
	e, gh, gl := setup(t)
	m := start(t, e)
	m = goTo(t, m, repoRow, ghAcct.ID, "")
	m = press(t, m, "enter")
	s := screen(m)
	if !strings.Contains(s, "main") || !strings.Contains(s, "⇄ ↑1") || !strings.Contains(s, "⇄ +") {
		t.Fatalf("branch badges missing:\n%s", s)
	}

	m = goTo(t, m, branchRow, ghAcct.ID, "main")
	m = press(t, m, "p")
	if m.modal != confirmModal || !strings.Contains(screen(m), "Fast-forward") {
		t.Fatalf("no confirm dialog:\n%s", screen(m))
	}
	m = press(t, m, "n")
	if gl.Head("main") == gh.Head("main") {
		t.Fatal("pushed despite cancelling")
	}
	m = press(t, m, "p", "y")
	if gl.Head("main") != gh.Head("main") {
		t.Fatalf("not pushed; status=%q", m.status)
	}
	if !strings.Contains(screen(m), "✓") {
		t.Fatalf("no success status:\n%s", screen(m))
	}
}

func TestMarkAndMergeBranches(t *testing.T) {
	e, gh, _ := setup(t)
	m := start(t, e)
	m = goTo(t, m, repoRow, ghAcct.ID, "")
	m = press(t, m, "enter")
	m = goTo(t, m, branchRow, ghAcct.ID, "feat")
	m = press(t, m, "m")
	if m.mark == nil || !strings.Contains(screen(m), "◆") {
		t.Fatal("mark not shown")
	}
	m = goTo(t, m, branchRow, ghAcct.ID, "main")
	m = press(t, m, "m", "y")
	if gh.Head("main") != gh.Head("feat") {
		t.Fatalf("main not fast-forwarded to feat; status=%q", m.status)
	}
	if m.mark != nil {
		t.Fatal("mark not cleared after merge")
	}
}

func TestFilterFindsBranch(t *testing.T) {
	e, _, _ := setup(t)
	m := start(t, e)
	m = goTo(t, m, repoRow, ghAcct.ID, "")
	m = press(t, m, "enter", "/", "f", "e", "a", "t", "enter")
	var branches []string
	for _, r := range m.rows {
		if r.kind == branchRow {
			branches = append(branches, r.acctID+" "+r.branch)
		}
	}
	if len(branches) != 1 || branches[0] != ghAcct.ID+" feat" {
		t.Fatalf("filtered rows = %v", branches)
	}
	m = press(t, m, "esc")
	if m.filter.Value() != "" {
		t.Fatal("esc did not clear filter")
	}
}

func typeText(t *testing.T, m Model, text string) Model {
	t.Helper()
	nm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text)})
	return drain(t, nm.(Model), cmd)
}

func TestSyncWholeRepo(t *testing.T) {
	e, gh, gl := setup(t)
	m := start(t, e)
	m = goTo(t, m, repoRow, ghAcct.ID, "")
	m = press(t, m, "enter") // fetch to get summaries
	if !strings.Contains(screen(m), "≠2") {
		t.Fatalf("repo summary missing:\n%s", screen(m))
	}
	m = press(t, m, "s")
	if m.modal != confirmModal || !strings.Contains(screen(m), "2 branch(es)") {
		t.Fatalf("no sync dialog:\n%s", screen(m))
	}
	m = press(t, m, "y")
	if gl.Head("main") != gh.Head("main") || gl.Head("feat") != gh.Head("feat") {
		t.Fatalf("not synced; status=%q", m.status)
	}
}

func TestDetailsShowsCommitsMissingOnMirror(t *testing.T) {
	e, _, _ := setup(t)
	m := start(t, e)
	m = goTo(t, m, repoRow, ghAcct.ID, "")
	m = press(t, m, "enter")
	m = goTo(t, m, branchRow, ghAcct.ID, "main")
	m = press(t, m, "d")
	s := screen(m)
	if m.modal != detailsModal || !strings.Contains(s, "ahead on github") || !strings.Contains(s, "Only here") {
		t.Fatalf("details:\n%s", s)
	}
	m = press(t, m, "q") // any key closes
	if m.modal != noModal {
		t.Fatal("details did not close")
	}
}

func TestNewBranchAndDelete(t *testing.T) {
	e, gh, _ := setup(t)
	m := start(t, e)
	m = goTo(t, m, repoRow, ghAcct.ID, "")
	m = press(t, m, "enter")
	m = goTo(t, m, branchRow, ghAcct.ID, "feat")
	m = press(t, m, "b")
	if m.modal != inputModal {
		t.Fatal("no input prompt")
	}
	m = typeText(t, m, "release")
	m = press(t, m, "enter")
	if gh.Head("release") != gh.Head("feat") {
		t.Fatalf("branch not created; status=%q", m.status)
	}
	m = goTo(t, m, branchRow, ghAcct.ID, "release")
	m = press(t, m, "D")
	if m.modal != confirmModal || !m.confirm.danger {
		t.Fatalf("no destructive confirm:\n%s", screen(m))
	}
	m = press(t, m, "y")
	if gh.Head("release") != "" {
		t.Fatalf("branch not deleted; status=%q", m.status)
	}
	m = goTo(t, m, branchRow, ghAcct.ID, "main")
	m = press(t, m, "D")
	if m.modal != noModal || !strings.Contains(m.status, "default branch") {
		t.Fatalf("default branch delete should be refused; status=%q", m.status)
	}
}

func TestAttentionFilterAndFetchAll(t *testing.T) {
	e, _, _ := setup(t)
	m := start(t, e)
	m = press(t, m, "F")
	if !strings.Contains(screen(m), "need attention") {
		t.Fatalf("account attention count missing:\n%s", screen(m))
	}
	m = press(t, m, "!")
	var repos []string
	for _, r := range m.rows {
		if r.kind == repoRow {
			repos = append(repos, r.repoKey)
		}
	}
	// both foo repos differ (github is ahead), nothing else exists
	if len(repos) != 2 {
		t.Fatalf("filtered repos = %v", repos)
	}
}

func TestCreateMirrorOnThirdAccount(t *testing.T) {
	e, gh, _ := setup(t)
	m := start(t, e)
	m = goTo(t, m, repoRow, ghAcct.ID, "")
	m = press(t, m, "M")
	if m.modal != confirmModal || !strings.Contains(screen(m), "codeberg.org/alice") {
		t.Fatalf("mirror dialog:\n%s", screen(m))
	}
	m = press(t, m, "y")
	r := made["codeberg.org:alice/foo"]
	if r == nil || r.Head("main") != gh.Head("main") || r.Head("feat") != gh.Head("feat") {
		t.Fatalf("mirror not created/pushed; status=%q", m.status)
	}
}

func TestCloneThenPull(t *testing.T) {
	e, gh, _ := setup(t)
	m := start(t, e)
	m = goTo(t, m, repoRow, ghAcct.ID, "")
	m = press(t, m, "c", "y")
	cl := e.Clones(mustRepo(t, e, "github.com:alice/foo"))
	if len(cl) != 1 {
		t.Fatalf("not cloned; status=%q", m.status)
	}
	want := gh.Commit("main", "newer")
	m = press(t, m, "enter")
	m = goTo(t, m, branchRow, ghAcct.ID, "main")
	m = press(t, m, "u", "y")
	if got := testgit.Git(t, cl[0].Path, "rev-parse", "HEAD"); got != want {
		t.Fatalf("clone not updated; status=%q", m.status)
	}
}

func mustRepo(t *testing.T, e *core.Engine, key string) hosts.Repo {
	t.Helper()
	r, ok := e.Repo(key)
	if !ok {
		t.Fatalf("no repo %s", key)
	}
	return r
}

func TestLegendShowsKeysForSelection(t *testing.T) {
	e, _, _ := setup(t)
	m := start(t, e)
	m = goTo(t, m, repoRow, ghAcct.ID, "")
	m = press(t, m, "enter")
	m = goTo(t, m, branchRow, ghAcct.ID, "main")
	s := screen(m)
	for _, want := range []string{" p  push", " u  pull", " d  details", " S  settings", " q  quit"} {
		if !strings.Contains(s, want) {
			t.Errorf("legend lacks %q:\n%s", want, s)
		}
	}
	m = goTo(t, m, repoRow, ghAcct.ID, "")
	if s := screen(m); !strings.Contains(s, " v  private/public") || !strings.Contains(s, " s  sync") {
		t.Errorf("repo legend wrong:\n%s", s)
	}
}

func TestToggleVisibility(t *testing.T) {
	e, _, _ := setup(t)
	m := start(t, e)
	m = goTo(t, m, repoRow, ghAcct.ID, "")
	if !strings.Contains(screen(m), "alice/foo public") {
		t.Fatalf("visibility tag missing:\n%s", screen(m))
	}
	m = press(t, m, "v")
	if m.modal != confirmModal || !strings.Contains(screen(m), "private") {
		t.Fatalf("no confirm:\n%s", screen(m))
	}
	m = press(t, m, "y")
	if r := mustRepo(t, e, "github.com:alice/foo"); !r.Private {
		t.Fatalf("not private; status=%q", m.status)
	}
	m = press(t, m, "v") // back to public: destructive dialog
	if !m.confirm.danger {
		t.Fatal("making a repo public must be marked dangerous")
	}
}

func TestSettingsToggleAndSave(t *testing.T) {
	e, _, _ := setup(t)
	saved := 0
	e.Save = func() error { saved++; return nil }
	m := start(t, e)
	m = press(t, m, "S")
	if m.modal != settingsModal || !strings.Contains(screen(m), "Show archived repos and forks") {
		t.Fatalf("settings:\n%s", screen(m))
	}
	m = press(t, m, "enter") // first item: show hidden
	if !e.Cfg.ShowHidden || !m.showHidden || saved != 1 {
		t.Fatalf("toggle not applied/saved: cfg=%v model=%v saved=%d", e.Cfg.ShowHidden, m.showHidden, saved)
	}
	// clone dir prompt
	for i := 0; i < 4; i++ {
		m = press(t, m, "down")
	}
	m = press(t, m, "enter")
	if m.modal != inputModal {
		t.Fatal("clone dir should open a prompt")
	}
	m.input.SetValue("~/code")
	m = press(t, m, "enter")
	if e.Cfg.CloneDir != "~/code" || m.modal != settingsModal || saved != 2 {
		t.Fatalf("clone dir=%q modal=%v saved=%d", e.Cfg.CloneDir, m.modal, saved)
	}
	m = press(t, m, "esc")
	if m.modal != noModal {
		t.Fatal("esc should close settings")
	}
}
