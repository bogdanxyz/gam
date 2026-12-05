package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gam/internal/config"
	"gam/internal/gitstore"
	"gam/internal/hosts"
	"gam/internal/testgit"
)

func TestMain(m *testing.M) {
	testgit.Isolate()
	os.Exit(m.Run())
}

var ctx = context.Background()

// fakeClient serves an account's repos from the world and creates new bare
// remotes on CreateRepo.
type fakeClient struct {
	t    *testing.T
	w    *world
	acct config.Account
}

func (f fakeClient) WhoAmI(context.Context) (string, error) { return "alice", nil }
func (f fakeClient) ListRepos(context.Context) ([]hosts.Repo, error) {
	return f.w.repos[f.acct.ID], nil
}
func (f fakeClient) SetPrivate(_ context.Context, r hosts.Repo, private bool) error {
	for i, x := range f.w.repos[f.acct.ID] {
		if x.Key == r.Key {
			f.w.repos[f.acct.ID][i].Private = private
		}
	}
	return nil
}
func (f fakeClient) CreateRepo(_ context.Context, n hosts.NewRepo) (hosts.Repo, error) {
	r := testgit.New(f.t)
	rp := repo(f.acct, n.Name, r)
	rp.Private = n.Private
	f.w.repos[f.acct.ID] = append(f.w.repos[f.acct.ID], rp)
	f.w.remotes[rp.Key] = r
	return rp, nil
}

type fakeTokens struct{}

func (fakeTokens) Token(context.Context, config.Account) (string, error) { return "tok", nil }

var (
	ghAcct = config.Account{ID: "github.com/alice", Kind: config.KindGitHub, BaseURL: "https://github.com", User: "alice"}
	glAcct = config.Account{ID: "gitlab.com/alice", Kind: config.KindGitLab, BaseURL: "https://gitlab.com", User: "alice"}
)

func repo(acct config.Account, name string, r *testgit.Remote) hosts.Repo {
	return hosts.Repo{Key: acct.Host() + ":alice/" + name, Path: "alice/" + name, Name: name,
		CloneURL: r.Bare, DefaultBranch: "main", AccountID: acct.ID}
}

// world is two accounts with fake remotes behind them.
type world struct {
	e       *Engine
	repos   map[string][]hosts.Repo
	remotes map[string]*testgit.Remote
}

func newWorld(t *testing.T, cfg *config.Config) *world {
	t.Helper()
	if cfg == nil {
		cfg = &config.Config{}
	}
	cfg.Accounts = []config.Account{ghAcct, glAcct}
	cfg.ScanRoots = []string{filepath.Join(t.TempDir(), "none")}
	w := &world{repos: map[string][]hosts.Repo{}, remotes: map[string]*testgit.Remote{}}
	w.e = New(cfg, t.TempDir(), fakeTokens{})
	w.e.NewClient = func(a config.Account, _ hosts.TokenFunc) hosts.Client { return fakeClient{t: t, w: w, acct: a} }
	return w
}

func (w *world) add(t *testing.T, acct config.Account, name string, r *testgit.Remote) hosts.Repo {
	t.Helper()
	rp := repo(acct, name, r)
	w.repos[acct.ID] = append(w.repos[acct.ID], rp)
	for _, a := range []config.Account{ghAcct, glAcct} {
		if err := w.e.RefreshRepos(ctx, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	return rp
}

func branch(t *testing.T, e *Engine, r hosts.Repo, name string) BranchStatus {
	t.Helper()
	if err := e.Fetch(ctx, r); err != nil {
		t.Fatal(err)
	}
	bs, err := e.Branches(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bs {
		if b.Name == name {
			return b
		}
	}
	t.Fatalf("branch %s not found in %+v", name, bs)
	return BranchStatus{}
}

func TestMirrorMatchedByName(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	w := newWorld(t, nil)
	foo := w.add(t, ghAcct, "foo", gh)
	glFoo := w.add(t, glAcct, "foo", testgit.CloneOf(t, gh))
	w.add(t, glAcct, "other", testgit.New(t))
	if m, ok := w.e.Mirror(foo); !ok || m.Key != glFoo.Key {
		t.Fatalf("mirror = %+v %v", m, ok)
	}
	if b := branch(t, w.e, foo, "main"); b.Mirror.Rel.Kind != gitstore.Same || !b.Default {
		t.Fatalf("badge = %+v", b)
	}
}

func TestPushAheadBranchToMirror(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	gl := testgit.CloneOf(t, gh)
	w := newWorld(t, nil)
	foo := w.add(t, ghAcct, "foo", gh)
	w.add(t, glAcct, "foo", gl)
	want := gh.Commit("main", "new")

	if b := branch(t, w.e, foo, "main"); b.Mirror.Rel != (gitstore.Relation{Kind: gitstore.Ahead, Ahead: 1}) {
		t.Fatalf("badge = %+v", b.Mirror)
	}
	acts, err := w.e.PlanPush(ctx, foo, "main")
	if err != nil || len(acts) != 1 {
		t.Fatalf("acts=%v err=%v", acts, err)
	}
	a := acts[0]
	if a.To != "gitlab.com:alice/foo@main" || a.Count != 1 || a.SrcSHA != want {
		t.Fatalf("action = %+v", a)
	}
	if err := w.e.Execute(ctx, a); err != nil {
		t.Fatal(err)
	}
	if gl.Head("main") != want {
		t.Fatal("gitlab not updated")
	}
	if b := branch(t, w.e, foo, "main"); b.Mirror.Rel.Kind != gitstore.Same {
		t.Fatalf("after push badge = %+v", b.Mirror)
	}
}

func TestPushFromBehindSidePullsMirrorIn(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	gl := testgit.CloneOf(t, gh)
	w := newWorld(t, nil)
	foo := w.add(t, ghAcct, "foo", gh)
	w.add(t, glAcct, "foo", gl)
	want := gl.Commit("main", "on gitlab")

	acts, err := w.e.PlanPush(ctx, foo, "main")
	if err != nil || len(acts) != 1 || acts[0].To != "github.com:alice/foo@main" {
		t.Fatalf("acts=%+v err=%v", acts, err)
	}
	must(t, w.e.Execute(ctx, acts[0]))
	if gh.Head("main") != want {
		t.Fatal("github not updated")
	}
}

func TestPushCreatesBranchMissingOnMirror(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	gl := testgit.CloneOf(t, gh)
	w := newWorld(t, nil)
	foo := w.add(t, ghAcct, "foo", gh)
	w.add(t, glAcct, "foo", gl)
	want := gh.Commit("feat", "f")

	if b := branch(t, w.e, foo, "feat"); b.Mirror.Rel.Kind != gitstore.OtherMissing {
		t.Fatalf("badge = %+v", b.Mirror)
	}
	acts, err := w.e.PlanPush(ctx, foo, "feat")
	if err != nil || len(acts) != 1 || acts[0].DstSHA != "" {
		t.Fatalf("acts=%+v err=%v", acts, err)
	}
	must(t, w.e.Execute(ctx, acts[0]))
	if gl.Head("feat") != want {
		t.Fatal("branch not created on gitlab")
	}
}

func TestPushRefusesDivergedAndInSync(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	gl := testgit.CloneOf(t, gh)
	w := newWorld(t, nil)
	foo := w.add(t, ghAcct, "foo", gh)
	w.add(t, glAcct, "foo", gl)

	var re *RefusedError
	if _, err := w.e.PlanPush(ctx, foo, "main"); !errors.As(err, &re) {
		t.Fatalf("in sync: err = %v", err)
	}
	gh.Commit("main", "a")
	gl.Commit("main", "b")
	if b := branch(t, w.e, foo, "main"); b.Mirror.Rel.Kind != gitstore.Diverged {
		t.Fatalf("badge = %+v", b.Mirror)
	}
	if _, err := w.e.PlanPush(ctx, foo, "main"); !errors.As(err, &re) {
		t.Fatalf("diverged: err = %v", err)
	}
}

func TestLocalCloneAheadIsPushedWithUsersGit(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	w := newWorld(t, &config.Config{Local: map[string]string{}})
	foo := w.add(t, ghAcct, "foo", gh)
	// The fake remote's work tree is a real local clone with "origin" → bare.
	w.e.Cfg.Local[foo.Key] = gh.Work
	must(t, w.e.ScanLocal())
	testgit.Git(t, gh.Work, "commit", "-q", "--allow-empty", "-m", "local only")
	want := testgit.Git(t, gh.Work, "rev-parse", "HEAD")

	b := branch(t, w.e, foo, "main")
	if b.Local.Rel != (gitstore.Relation{Kind: gitstore.Ahead, Ahead: 1}) || b.Mirror.Has {
		t.Fatalf("badges = %+v", b)
	}
	acts, err := w.e.PlanPush(ctx, foo, "main")
	if err != nil || len(acts) != 1 || acts[0].Kind != LocalPush {
		t.Fatalf("acts=%+v err=%v", acts, err)
	}
	must(t, w.e.Execute(ctx, acts[0]))
	if gh.Head("main") != want {
		t.Fatal("local push did not land")
	}
}

func TestMergeAcrossHostsAndNames(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	gl := testgit.CloneOf(t, gh) // shares history but has a different name → no mirror
	w := newWorld(t, nil)
	foo := w.add(t, ghAcct, "foo", gh)
	bar := w.add(t, glAcct, "bar", gl)
	want := gh.Commit("feat", "feature")

	a, err := w.e.PlanMerge(ctx, foo, "feat", bar, "main")
	if err != nil {
		t.Fatal(err)
	}
	if a.Count != 1 || a.To != "gitlab.com:alice/bar@main" {
		t.Fatalf("action = %+v", a)
	}
	must(t, w.e.Execute(ctx, a))
	if gl.Head("main") != want {
		t.Fatal("bar main not fast-forwarded")
	}
	var re *RefusedError
	if _, err := w.e.PlanMerge(ctx, foo, "feat", bar, "main"); !errors.As(err, &re) {
		t.Fatalf("second merge should be a no-op refusal, got %v", err)
	}
}

func TestMergeRefusesWhenTargetHasExtraCommits(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	gh.Commit("feat", "f")
	gh.Commit("main", "main moved")
	w := newWorld(t, nil)
	foo := w.add(t, ghAcct, "foo", gh)
	var re *RefusedError
	if _, err := w.e.PlanMerge(ctx, foo, "feat", foo, "main"); !errors.As(err, &re) {
		t.Fatalf("err = %v", err)
	}
}

func TestMirrorOverrideFromConfig(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	cfg := &config.Config{Mirrors: []config.Mirror{{Repos: []string{"github.com:alice/foo", "gitlab.com:alice/foo-mirror"}}}}
	w := newWorld(t, cfg)
	foo := w.add(t, ghAcct, "foo", gh)
	fm := w.add(t, glAcct, "foo-mirror", testgit.CloneOf(t, gh))
	if m, ok := w.e.Mirror(foo); !ok || m.Key != fm.Key {
		t.Fatalf("mirror = %+v %v", m, ok)
	}
}

func TestRepoCacheSurvivesRestart(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	w := newWorld(t, nil)
	w.add(t, ghAcct, "foo", gh)
	e2 := New(w.e.Cfg, w.e.CacheDir, fakeTokens{})
	e2.LoadCache()
	if rs := e2.Repos(ghAcct.ID); len(rs) != 1 || rs[0].Name != "foo" {
		t.Fatalf("cached repos = %+v", rs)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
