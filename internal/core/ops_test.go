package core

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"gam/internal/config"
	"gam/internal/gitstore"
	"gam/internal/testgit"
)

func TestSyncBringsAllBranchesLevelAndSkipsDiverged(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	gh.Commit("both", "base2")
	gl := testgit.CloneOf(t, gh)
	w := newWorld(t, nil)
	foo := w.add(t, ghAcct, "foo", gh)
	w.add(t, glAcct, "foo", gl)

	ghMain := gh.Commit("main", "gh ahead") // → gitlab
	glOnly := gl.Commit("gl-feature", "x")  // → github (new)
	gh.Commit("both", "gh side")            // diverged
	gl.Commit("both", "gl side")

	b, err := w.e.PlanSync(ctx, foo)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Actions) != 2 || len(b.Skipped) != 1 || !strings.Contains(b.Skipped[0], "both") {
		t.Fatalf("batch = %+v", b)
	}
	res, err := w.e.ExecuteBatch(ctx, b)
	if err != nil || res.Done != 2 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if gl.Head("main") != ghMain || gh.Head("gl-feature") != glOnly {
		t.Fatal("branches not synced")
	}
	var re *RefusedError
	if _, err := w.e.PlanSync(ctx, foo); !errors.As(err, &re) {
		t.Fatalf("second sync should only find the diverged branch: %v", err)
	}
}

func TestCreateMirrorPushesEveryBranch(t *testing.T) {
	gh := testgit.New(t)
	main := gh.Commit("main", "base")
	feat := gh.Commit("feat", "f")
	w := newWorld(t, nil)
	foo := w.add(t, ghAcct, "foo", gh)
	foo.Private = true

	targets := w.e.MirrorTargets(foo)
	if len(targets) != 1 || targets[0].ID != glAcct.ID {
		t.Fatalf("targets = %+v", targets)
	}
	nr, res, err := w.e.CreateMirror(ctx, foo, glAcct.ID)
	if err != nil || res.Done != 2 || !nr.Private {
		t.Fatalf("nr=%+v res=%+v err=%v", nr, res, err)
	}
	gl := w.remotes[nr.Key]
	if gl.Head("main") != main || gl.Head("feat") != feat {
		t.Fatal("mirror missing branches")
	}
	if m, ok := w.e.Mirror(foo); !ok || m.Key != nr.Key {
		t.Fatal("new repo not paired as mirror")
	}
	if len(w.e.MirrorTargets(foo)) != 0 {
		t.Fatal("gitlab should no longer be a target")
	}
}

func TestCloneThenPullAndDetails(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	root := t.TempDir()
	w := newWorld(t, &config.Config{CloneDir: root})
	foo := w.add(t, ghAcct, "foo", gh)

	dest, err := w.e.Clone(ctx, foo)
	if err != nil || dest != filepath.Join(root, "foo") {
		t.Fatalf("dest=%s err=%v", dest, err)
	}
	if b := branch(t, w.e, foo, "main"); b.Local.Rel.Kind != gitstore.Same {
		t.Fatalf("fresh clone badge = %+v", b.Local)
	}
	if _, err := w.e.Clone(ctx, foo); err == nil {
		t.Fatal("second clone should be refused")
	}

	want := gh.Commit("main", "remote only")
	if b := branch(t, w.e, foo, "main"); b.Local.Rel.Kind != gitstore.Behind {
		t.Fatalf("badge = %+v", b.Local)
	}
	d, err := w.e.BranchDetails(ctx, foo, "main")
	if err != nil || len(d.OnlyRemote) != 1 || d.OnlyRemote[0].Subject != "remote only" || !d.CheckedOut || len(d.Recent) != 2 {
		t.Fatalf("details=%+v err=%v", d, err)
	}
	a, err := w.e.PlanPull(ctx, foo, "main")
	if err != nil || a.Count != 1 || a.Note == "" {
		t.Fatalf("pull plan=%+v err=%v", a, err)
	}
	must(t, w.e.Execute(ctx, a))
	if got := testgit.Git(t, dest, "rev-parse", "HEAD"); got != want {
		t.Fatal("clone not fast-forwarded")
	}
	var re *RefusedError
	if _, err := w.e.PlanPull(ctx, foo, "main"); !errors.As(err, &re) {
		t.Fatalf("up-to-date pull should be refused: %v", err)
	}
}

func TestCreateAndDeleteBranch(t *testing.T) {
	gh := testgit.New(t)
	sha := gh.Commit("main", "base")
	w := newWorld(t, nil)
	foo := w.add(t, ghAcct, "foo", gh)

	must(t, w.e.CreateBranch(ctx, foo, "main", "release/1.0"))
	if gh.Head("release/1.0") != sha {
		t.Fatal("branch not created")
	}
	var re *RefusedError
	if err := w.e.CreateBranch(ctx, foo, "main", "release/1.0"); !errors.As(err, &re) {
		t.Fatalf("duplicate create: %v", err)
	}
	if _, err := w.e.PlanDelete(ctx, foo, "main"); !errors.As(err, &re) {
		t.Fatalf("deleting default branch must be refused: %v", err)
	}
	gh.Commit("release/1.0", "hotfix")
	a, err := w.e.PlanDelete(ctx, foo, "release/1.0")
	if err != nil || a.Count != 1 || !strings.Contains(a.Note, "not on main") {
		t.Fatalf("plan=%+v err=%v", a, err)
	}
	must(t, w.e.Execute(ctx, a))
	if gh.Head("release/1.0") != "" {
		t.Fatal("branch not deleted")
	}
}

func TestIgnoredReposAreHidden(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	w := newWorld(t, &config.Config{Ignore: []string{"github:alice/sc*"}})
	w.add(t, ghAcct, "foo", gh)
	w.add(t, ghAcct, "scratch", testgit.New(t))
	if rs := w.e.Repos(ghAcct.ID); len(rs) != 1 || rs[0].Name != "foo" {
		t.Fatalf("repos = %+v", rs)
	}
}

func TestSummaryCountsOutOfSync(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	gl := testgit.CloneOf(t, gh)
	w := newWorld(t, nil)
	foo := w.add(t, ghAcct, "foo", gh)
	w.add(t, glAcct, "foo", gl)
	gh.Commit("feat", "x")
	must(t, w.e.Fetch(ctx, foo))
	if s := w.e.RepoSummary(ctx, foo); s.Branches != 2 || s.OutOfSync != 1 || !s.Known {
		t.Fatalf("summary = %+v", s)
	}
}
