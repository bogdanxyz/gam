package localscan

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestKeyFromURL(t *testing.T) {
	cases := map[string]string{
		"git@github.com:Alice/Foo.git":                "github.com:alice/foo",
		"https://github.com/alice/foo":                "github.com:alice/foo",
		"https://github.com/alice/foo.git/":           "github.com:alice/foo",
		"ssh://git@gitlab.com/grp/sub/proj.git":       "gitlab.com:grp/sub/proj",
		"ssh://git@gitlab.example.com:2222/a/b.git":   "gitlab.example.com:a/b",
		"https://oauth2:tok@gitlab.com/alice/bar.git": "gitlab.com:alice/bar",
		"github.com:alice/foo":                        "github.com:alice/foo",
	}
	for in, want := range cases {
		got, ok := KeyFromURL(in)
		if !ok || got != want {
			t.Errorf("KeyFromURL(%q) = %q,%v want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "/home/me/repo", "file:///tmp/x", "../rel"} {
		if k, ok := KeyFromURL(bad); ok {
			t.Errorf("KeyFromURL(%q) = %q, want not ok", bad, k)
		}
	}
}

func TestScanFindsClonesAndAllRemotes(t *testing.T) {
	os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	mk := func(rel string, remotes map[string]string) string {
		p := filepath.Join(root, rel)
		run(t, "", "init", "-q", p)
		for n, u := range remotes {
			run(t, p, "remote", "add", n, u)
		}
		return p
	}
	foo := mk("a/foo", map[string]string{
		"origin": "git@github.com:alice/foo.git",
		"gl":     "https://gitlab.com/alice/foo.git",
	})
	mk("a/b/c/d/too-deep", map[string]string{"origin": "git@github.com:alice/deep.git"})
	dup := mk("z/foo-copy", map[string]string{"origin": "https://github.com/alice/foo"})
	// a nested repo inside a clone must not be descended into
	mk("a/foo/vendor/inner", map[string]string{"origin": "git@github.com:alice/inner.git"})

	idx, err := Scan([]string{root}, 3)
	if err != nil {
		t.Fatal(err)
	}
	gh := idx["github.com:alice/foo"]
	if len(gh) != 2 || gh[0].Path != foo || gh[0].Remote != "origin" || gh[1].Path != dup {
		t.Fatalf("github foo = %+v", gh)
	}
	if gl := idx["gitlab.com:alice/foo"]; len(gl) != 1 || gl[0].Remote != "gl" {
		t.Fatalf("gitlab foo = %+v", gl)
	}
	if _, ok := idx["github.com:alice/deep"]; ok {
		t.Fatal("scanned past depth limit")
	}
	if _, ok := idx["github.com:alice/inner"]; ok {
		t.Fatal("descended into a clone")
	}
}

func TestScanSkipsMissingRoot(t *testing.T) {
	idx, err := Scan([]string{filepath.Join(t.TempDir(), "nope")}, 3)
	if err != nil || len(idx) != 0 {
		t.Fatalf("idx=%v err=%v", idx, err)
	}
}

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}
