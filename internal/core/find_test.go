package core

import (
	"strings"
	"testing"

	"gam/internal/testgit"
)

func TestFindRepoAndBranch(t *testing.T) {
	gh := testgit.New(t)
	gh.Commit("main", "base")
	w := newWorld(t, nil)
	w.add(t, ghAcct, "foo", gh)
	w.add(t, glAcct, "foo", testgit.CloneOf(t, gh))
	w.add(t, ghAcct, "bar", testgit.New(t))

	for _, spec := range []string{"github.com:alice/foo", "github:Alice/Foo"} {
		if r, err := w.e.FindRepo(spec); err != nil || r.Key != "github.com:alice/foo" {
			t.Errorf("%s → %+v %v", spec, r, err)
		}
	}
	if r, err := w.e.FindRepo("bar"); err != nil || r.Name != "bar" {
		t.Errorf("bar → %+v %v", r, err)
	}
	if _, err := w.e.FindRepo("foo"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Errorf("foo should be ambiguous: %v", err)
	}
	if _, err := w.e.FindRepo("nope"); err == nil {
		t.Error("nope should not resolve")
	}
	r, b, err := w.e.FindBranch("gitlab:alice/foo@feat/x")
	if err != nil || r.Key != "gitlab.com:alice/foo" || b != "feat/x" {
		t.Errorf("branch spec → %s %s %v", r.Key, b, err)
	}
	if _, b, _ := w.e.FindBranch("bar"); b != "main" {
		t.Errorf("default branch = %q", b)
	}
}
