// Package testgit builds throwaway git remotes for tests: a bare repo that
// plays GitHub or GitLab, plus a work tree to make commits from.
package testgit

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Isolate makes git ignore the developer's own configuration. Call from TestMain.
func Isolate() {
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
		// Hardened setting some users have: bare repos only with an explicit --git-dir.
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "safe.bareRepository", "GIT_CONFIG_VALUE_0": "explicit",
	} {
		os.Setenv(k, v)
	}
}

// Git runs git in dir and returns trimmed output, failing the test on error.
func Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func refExists(dir, ref string) bool {
	c := exec.Command("git", "--git-dir="+gitDir(dir), "rev-parse", "--verify", "-q", ref)
	return c.Run() == nil
}

// Remote is a fake hosted repository.
type Remote struct {
	t    testing.TB
	Bare string
	Work string
}

// New creates an empty remote.
func New(t testing.TB) *Remote {
	t.Helper()
	root := t.TempDir()
	r := &Remote{t: t, Bare: filepath.Join(root, "remote.git"), Work: filepath.Join(root, "work")}
	Git(t, root, "init", "-q", "--bare", "-b", "main", r.Bare)
	Git(t, root, "init", "-q", "-b", "main", r.Work)
	Git(t, r.Work, "remote", "add", "origin", r.Bare)
	return r
}

// CloneOf creates a new remote holding the same branches as src.
func CloneOf(t testing.TB, src *Remote) *Remote {
	t.Helper()
	o := New(t)
	Git(t, o.Work, "fetch", "-q", src.Bare, "+refs/heads/*:refs/remotes/src/*")
	for _, b := range strings.Fields(Git(t, "", "--git-dir="+src.Bare, "for-each-ref", "--format=%(refname:short)", "refs/heads")) {
		Git(t, o.Work, "push", "-q", "origin", "refs/remotes/src/"+b+":refs/heads/"+b)
	}
	return o
}

// Commit makes an empty commit on branch (creating it from the current HEAD
// if needed), pushes it, and returns its SHA.
func (r *Remote) Commit(branch, msg string) string {
	r.t.Helper()
	Git(r.t, r.Work, "fetch", "-q", "origin")
	switch {
	case refExists(r.Work, "refs/heads/"+branch):
		Git(r.t, r.Work, "checkout", "-q", branch)
		if refExists(r.Work, "refs/remotes/origin/"+branch) {
			Git(r.t, r.Work, "reset", "-q", "--hard", "origin/"+branch)
		}
	case refExists(r.Work, "refs/remotes/origin/"+branch):
		Git(r.t, r.Work, "checkout", "-q", "-b", branch, "origin/"+branch)
	case refExists(r.Work, "HEAD"):
		Git(r.t, r.Work, "checkout", "-q", "-b", branch)
	default:
		Git(r.t, r.Work, "checkout", "-q", "--orphan", branch)
	}
	Git(r.t, r.Work, "commit", "-q", "--allow-empty", "-m", msg)
	Git(r.t, r.Work, "push", "-q", "origin", branch)
	return Git(r.t, r.Work, "rev-parse", "HEAD")
}

// Head returns the SHA of branch on the remote ("" if missing).
func (r *Remote) Head(branch string) string {
	r.t.Helper()
	if !refExists(r.Bare, "refs/heads/"+branch) {
		return ""
	}
	return Git(r.t, "", "--git-dir="+r.Bare, "rev-parse", "refs/heads/"+branch)
}

// gitDir returns the git directory of a work tree or bare repo path.
func gitDir(p string) string {
	if fi, err := os.Stat(filepath.Join(p, ".git")); err == nil && fi.IsDir() {
		return filepath.Join(p, ".git")
	}
	return p
}
