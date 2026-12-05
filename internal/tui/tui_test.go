package tui

import (
	"context"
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

type fakeClient struct{ repos []hosts.Repo }

func (f fakeClient) WhoAmI(context.Context) (string, error)           { return "alice", nil }
func (f fakeClient) OwnedRepos(context.Context) ([]hosts.Repo, error) { return f.repos, nil }

type fakeTokens struct{}

func (fakeTokens) Token(context.Context, config.Account) (string, error) { return "tok", nil }

var (
	ghAcct = config.Account{ID: "github.com/alice", Kind: config.KindGitHub, BaseURL: "https://github.com", User: "alice"}
	glAcct = config.Account{ID: "gitlab.com/alice", Kind: config.KindGitLab, BaseURL: "https://gitlab.com", User: "alice"}
)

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
	cfg := &config.Config{Accounts: []config.Account{ghAcct, glAcct}, ScanRoots: []string{filepath.Join(t.TempDir(), "none")}}
	e := core.New(cfg, t.TempDir(), fakeTokens{})
	e.NewClient = func(a config.Account, _ hosts.TokenFunc) hosts.Client { return fakeClient{repos[a.ID]} }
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
		case reposMsg, scanMsg, branchesMsg, planMsg, execMsg:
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
