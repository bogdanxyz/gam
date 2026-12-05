package gitstore

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	isolateGit()
	os.Exit(m.Run())
}

// isolateGit makes every git process in tests ignore the developer's config.
func isolateGit() {
	os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Setenv("GIT_AUTHOR_NAME", "t")
	os.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	os.Setenv("GIT_COMMITTER_NAME", "t")
	os.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// fakeRemote is a bare repo acting as GitHub or GitLab, plus a work tree to commit from.
type fakeRemote struct {
	t    *testing.T
	Bare string
	Work string
}

func newRemote(t *testing.T) *fakeRemote {
	t.Helper()
	root := t.TempDir()
	r := &fakeRemote{t: t, Bare: filepath.Join(root, "remote.git"), Work: filepath.Join(root, "work")}
	git(t, root, "init", "-q", "--bare", "-b", "main", r.Bare)
	git(t, root, "init", "-q", "-b", "main", r.Work)
	git(t, r.Work, "remote", "add", "origin", r.Bare)
	return r
}

// cloneOf creates a second remote that starts with the same history as r.
func cloneOf(t *testing.T, r *fakeRemote) *fakeRemote {
	t.Helper()
	o := newRemote(t)
	git(t, o.Work, "fetch", "-q", r.Bare, "+refs/heads/*:refs/remotes/src/*")
	for _, b := range strings.Fields(git(t, r.Work, "for-each-ref", "--format=%(refname:short)", "refs/heads")) {
		git(t, o.Work, "push", "-q", "origin", "refs/remotes/src/"+b+":refs/heads/"+b)
	}
	return o
}

// commitOn makes a commit on branch (creating it from main if needed) and pushes it.
func (r *fakeRemote) commitOn(branch, msg string) string {
	r.t.Helper()
	git(r.t, r.Work, "fetch", "-q", "origin")
	if refExists(r.Work, "refs/heads/"+branch) {
		git(r.t, r.Work, "checkout", "-q", branch)
	} else if refExists(r.Work, "refs/remotes/origin/"+branch) {
		git(r.t, r.Work, "checkout", "-q", "-b", branch, "origin/"+branch)
	} else if hasCommits(r.Work) {
		git(r.t, r.Work, "checkout", "-q", "-b", branch)
	} else {
		git(r.t, r.Work, "checkout", "-q", "--orphan", branch)
	}
	git(r.t, r.Work, "commit", "-q", "--allow-empty", "-m", msg)
	git(r.t, r.Work, "push", "-q", "origin", branch)
	return git(r.t, r.Work, "rev-parse", "HEAD")
}

func refExists(dir, ref string) bool {
	c := exec.Command("git", "rev-parse", "--verify", "-q", ref)
	c.Dir = dir
	return c.Run() == nil
}

func hasCommits(dir string) bool {
	c := exec.Command("git", "rev-parse", "--verify", "-q", "HEAD")
	c.Dir = dir
	return c.Run() == nil
}

func (r *fakeRemote) head(branch string) string {
	r.t.Helper()
	return git(r.t, r.Bare, "rev-parse", "refs/heads/"+branch)
}

func openStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "store.git"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var ctx = context.Background()

func TestFetchAllListsBranchesInNamespace(t *testing.T) {
	gh := newRemote(t)
	main := gh.commitOn("main", "one")
	feat := gh.commitOn("feat/x", "two")
	s := openStore(t)

	if err := s.FetchAll(ctx, gh.Bare, "gh", nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.Branches(ctx, "gh")
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, b := range got {
		m[b.Name] = b.SHA
		if b.Time.IsZero() {
			t.Errorf("branch %s has no commit time", b.Name)
		}
	}
	if m["main"] != main || m["feat/x"] != feat || len(m) != 2 {
		t.Fatalf("branches = %v", m)
	}
	if other, _ := s.Branches(ctx, "gl"); len(other) != 0 {
		t.Fatalf("namespace leak: %v", other)
	}
}

func TestFetchAllPrunesDeletedBranches(t *testing.T) {
	gh := newRemote(t)
	gh.commitOn("main", "one")
	gh.commitOn("old", "two")
	s := openStore(t)
	must(t, s.FetchAll(ctx, gh.Bare, "gh", nil))
	git(t, gh.Work, "push", "-q", "origin", ":old")
	must(t, s.FetchAll(ctx, gh.Bare, "gh", nil))
	if _, ok, _ := s.SHA(ctx, "gh", "old"); ok {
		t.Fatal("deleted branch still present")
	}
}

func TestRelate(t *testing.T) {
	gh := newRemote(t)
	gh.commitOn("main", "base")
	gl := cloneOf(t, gh)
	s := openStore(t)

	check := func(name string, want Relation) {
		t.Helper()
		must(t, s.FetchAll(ctx, gh.Bare, "gh", nil))
		must(t, s.FetchAll(ctx, gl.Bare, "gl", nil))
		got, err := s.Relate(ctx, "gh", "gl", "main")
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s: got %+v want %+v", name, got, want)
		}
	}

	check("same", Relation{Kind: Same})
	gh.commitOn("main", "a1")
	gh.commitOn("main", "a2")
	check("ahead", Relation{Kind: Ahead, Ahead: 2})
	gl.commitOn("main", "b1")
	check("diverged", Relation{Kind: Diverged, Ahead: 2, Behind: 1})

	// fresh pair where only the other side moved
	gh2 := newRemote(t)
	gh2.commitOn("main", "base")
	gl2 := cloneOf(t, gh2)
	gl2.commitOn("main", "b")
	s2 := openStore(t)
	must(t, s2.FetchAll(ctx, gh2.Bare, "gh", nil))
	must(t, s2.FetchAll(ctx, gl2.Bare, "gl", nil))
	if got, _ := s2.Relate(ctx, "gh", "gl", "main"); got != (Relation{Kind: Behind, Behind: 1}) {
		t.Fatalf("behind: %+v", got)
	}
	if got, _ := s2.Relate(ctx, "gh", "gl", "nope"); got.Kind != BothMissing {
		t.Fatalf("both missing: %+v", got)
	}
	gh2.commitOn("only-here", "x")
	must(t, s2.FetchAll(ctx, gh2.Bare, "gh", nil))
	if got, _ := s2.Relate(ctx, "gh", "gl", "only-here"); got.Kind != OtherMissing {
		t.Fatalf("other missing: %+v", got)
	}
	if got, _ := s2.Relate(ctx, "gl", "gh", "only-here"); got.Kind != SelfMissing {
		t.Fatalf("self missing: %+v", got)
	}
}

func TestPushFastForwardsAcrossRemotes(t *testing.T) {
	gh := newRemote(t)
	gh.commitOn("main", "base")
	gl := cloneOf(t, gh)
	want := gh.commitOn("main", "new")
	s := openStore(t)
	must(t, s.FetchAll(ctx, gh.Bare, "gh", nil))
	must(t, s.FetchAll(ctx, gl.Bare, "gl", nil))

	if err := s.FastForward(ctx, want, "gl", gl.Bare, "main", nil); err != nil {
		t.Fatal(err)
	}
	if gl.head("main") != want {
		t.Fatal("gitlab main not fast-forwarded")
	}
}

func TestPushCreatesMissingBranch(t *testing.T) {
	gh := newRemote(t)
	gh.commitOn("main", "base")
	gl := cloneOf(t, gh)
	want := gh.commitOn("feat", "f")
	s := openStore(t)
	must(t, s.FetchAll(ctx, gh.Bare, "gh", nil))
	must(t, s.FetchAll(ctx, gl.Bare, "gl", nil))
	must(t, s.FastForward(ctx, want, "gl", gl.Bare, "feat", nil))
	if gl.head("feat") != want {
		t.Fatal("branch not created")
	}
}

func TestFastForwardRefusesDivergence(t *testing.T) {
	gh := newRemote(t)
	gh.commitOn("main", "base")
	gl := cloneOf(t, gh)
	src := gh.commitOn("main", "a")
	before := gl.commitOn("main", "b")
	s := openStore(t)
	must(t, s.FetchAll(ctx, gh.Bare, "gh", nil))
	must(t, s.FetchAll(ctx, gl.Bare, "gl", nil))

	err := s.FastForward(ctx, src, "gl", gl.Bare, "main", nil)
	if err == nil || !strings.Contains(err.Error(), "not a fast-forward") {
		t.Fatalf("err = %v", err)
	}
	if gl.head("main") != before {
		t.Fatal("target moved despite refusal")
	}
}

func TestFastForwardIntoDifferentBranchName(t *testing.T) {
	gh := newRemote(t)
	gh.commitOn("main", "base")
	src := gh.commitOn("feat", "f")
	s := openStore(t)
	must(t, s.FetchAll(ctx, gh.Bare, "gh", nil))
	must(t, s.FastForward(ctx, src, "gh", gh.Bare, "main", nil))
	if gh.head("main") != src {
		t.Fatal("main not moved to feat")
	}
}

func TestFastForwardIsNoopWhenAlreadyThere(t *testing.T) {
	gh := newRemote(t)
	sha := gh.commitOn("main", "base")
	s := openStore(t)
	must(t, s.FetchAll(ctx, gh.Bare, "gh", nil))
	if err := s.FastForward(ctx, sha, "gh", gh.Bare, "main", nil); err != nil {
		t.Fatal(err)
	}
}

func TestFetchBranchBringsInForeignCommit(t *testing.T) {
	a := newRemote(t)
	a.commitOn("main", "base")
	b := cloneOf(t, a)
	sha := a.commitOn("main", "new")
	s := openStore(t)
	must(t, s.FetchAll(ctx, b.Bare, "b", nil))
	must(t, s.FetchBranch(ctx, a.Bare, "a", "main", nil))
	got, ok, err := s.SHA(ctx, "a", "main")
	if err != nil || !ok || got != sha {
		t.Fatalf("sha=%s ok=%v err=%v", got, ok, err)
	}
	must(t, s.FastForward(ctx, sha, "b", b.Bare, "main", nil))
	if b.head("main") != sha {
		t.Fatal("not pushed")
	}
}

func TestPushLocal(t *testing.T) {
	gh := newRemote(t)
	gh.commitOn("main", "base")
	git(t, gh.Work, "commit", "-q", "--allow-empty", "-m", "local only")
	want := git(t, gh.Work, "rev-parse", "HEAD")
	if err := PushLocal(ctx, gh.Work, "origin", "main"); err != nil {
		t.Fatal(err)
	}
	if gh.head("main") != want {
		t.Fatal("local push did not land")
	}
}

func TestCredentialHelperSuppliesToken(t *testing.T) {
	// Ask git for credentials through the same config gam uses for fetch/push.
	out, err := run(ctx, t.TempDir(), &Cred{User: "oauth2", Token: "s3cret"},
		strings.NewReader("protocol=https\nhost=example.com\n\n"), "credential", "fill")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "username=oauth2") || !strings.Contains(out, "password=s3cret") {
		t.Fatalf("credential fill = %q", out)
	}
}

func TestCredArgsNeverContainToken(t *testing.T) {
	c := &Cred{User: "oauth2", Token: "s3cret"}
	for _, a := range credArgs(c) {
		if strings.Contains(a, "s3cret") {
			t.Fatalf("token leaked into args: %q", a)
		}
	}
	env := credEnv(c)
	found := false
	for _, e := range env {
		if e == "GAM_GIT_TOKEN=s3cret" {
			found = true
		}
	}
	if !found {
		t.Fatal("token not passed via env")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
