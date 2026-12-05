package gitstore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogListsCommitsMissingFromOther(t *testing.T) {
	gh := newRemote(t)
	base := gh.commitOn("main", "base")
	gh.commitOn("main", "two")
	top := gh.commitOn("main", "three")
	s := openStore(t)
	must(t, s.FetchAll(ctx, gh.Bare, "gh", nil))

	cs, err := s.Log(ctx, base, top, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 || cs[0].Subject != "three" || cs[1].Subject != "two" || cs[0].SHA != top || cs[0].Author != "t" {
		t.Fatalf("log = %+v", cs)
	}
	if cs, _ := s.Log(ctx, "", top, 1); len(cs) != 1 {
		t.Fatalf("max not honoured: %+v", cs)
	}
}

func TestCreateAndDeleteRemoteBranch(t *testing.T) {
	gh := newRemote(t)
	sha := gh.commitOn("main", "base")
	s := openStore(t)
	must(t, s.FetchAll(ctx, gh.Bare, "gh", nil))

	must(t, s.CreateRemoteBranch(ctx, sha, "gh", gh.Bare, "topic", nil))
	if gh.head("topic") != sha {
		t.Fatal("branch not created")
	}
	if err := s.CreateRemoteBranch(ctx, sha, "gh", gh.Bare, "topic", nil); !errors.Is(err, ErrBranchExists) {
		t.Fatalf("second create: %v", err)
	}
	must(t, s.DeleteRemoteBranch(ctx, "gh", gh.Bare, "topic", nil))
	if refExists(gh.Bare, "refs/heads/topic") {
		t.Fatal("branch not deleted on remote")
	}
	if _, ok, _ := s.SHA(ctx, "gh", "topic"); ok {
		t.Fatal("cached ref not removed")
	}
}

func TestCloneConfiguresGamCredentialHelper(t *testing.T) {
	gh := newRemote(t)
	gh.commitOn("main", "base")
	dest := filepath.Join(t.TempDir(), "proj")
	must(t, Clone(ctx, gh.Bare, dest, nil, true))
	if _, err := os.Stat(filepath.Join(dest, ".git")); err != nil {
		t.Fatal("no clone")
	}
	cfg := git(t, dest, "config", "--get-all", "credential.helper")
	if !strings.Contains(cfg, "!gam credential") {
		t.Fatalf("helper not configured: %q", cfg)
	}
	if err := Clone(ctx, gh.Bare, dest, nil, false); err == nil {
		t.Fatal("cloning into existing dir should fail")
	}
}

func TestPullFFCheckedOutAndOtherBranch(t *testing.T) {
	gh := newRemote(t)
	gh.commitOn("main", "base")
	gh.commitOn("feat", "f0")
	dest := filepath.Join(t.TempDir(), "proj")
	must(t, Clone(ctx, gh.Bare, dest, nil, false))
	git(t, dest, "branch", "-q", "feat", "origin/feat")
	wantMain := gh.commitOn("main", "remote main")
	wantFeat := gh.commitOn("feat", "remote feat")

	must(t, PullFF(ctx, dest, "origin", "main")) // checked out
	if got := git(t, dest, "rev-parse", "main"); got != wantMain {
		t.Fatalf("main = %s want %s", got, wantMain)
	}
	if got := git(t, dest, "rev-parse", "HEAD"); got != wantMain {
		t.Fatal("work tree not updated")
	}
	must(t, PullFF(ctx, dest, "origin", "feat")) // not checked out
	if got := git(t, dest, "rev-parse", "feat"); got != wantFeat {
		t.Fatalf("feat = %s want %s", got, wantFeat)
	}

	// local commit + remote commit = diverged: must refuse and leave things alone
	git(t, dest, "commit", "-q", "--allow-empty", "-m", "local")
	before := git(t, dest, "rev-parse", "main")
	gh.commitOn("main", "remote again")
	if err := PullFF(ctx, dest, "origin", "main"); err == nil {
		t.Fatal("diverged pull should fail")
	}
	if git(t, dest, "rev-parse", "main") != before {
		t.Fatal("local branch moved on refused pull")
	}
}
