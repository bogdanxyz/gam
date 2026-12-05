package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRoundTripAndDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "gam", "config.toml")
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.ScanRoots) != 1 || c.ScanRoots[0] != "~/Projects" {
		t.Fatalf("default scan roots = %v", c.ScanRoots)
	}
	c.Upsert(Account{ID: "github.com/alice", Kind: KindGitHub, BaseURL: "https://github.com", User: "alice", Auth: "oauth"})
	c.Upsert(Account{ID: "github.com/alice", Kind: KindGitHub, BaseURL: "https://github.com", User: "alice", Auth: "token"})
	c.Mirrors = []Mirror{{Repos: []string{"GitHub:Alice/Foo", "gitlab:alice/foo-mirror"}}}
	if err := c.Save(p); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("perm = %v", fi.Mode().Perm())
	}
	c2, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(c2.Accounts) != 1 || c2.Accounts[0].Auth != "token" {
		t.Fatalf("accounts = %+v", c2.Accounts)
	}
	if c2.Mirrors[0].Repos[0] != "github.com:alice/foo" || c2.Mirrors[0].Repos[1] != "gitlab.com:alice/foo-mirror" {
		t.Fatalf("mirror keys = %v", c2.Mirrors[0].Repos)
	}
	if !c2.Remove("github.com/alice") || len(c2.Accounts) != 0 {
		t.Fatal("remove failed")
	}
}

func TestHostOf(t *testing.T) {
	if h := HostOf("https://GitLab.example.com:8443/"); h != "gitlab.example.com" {
		t.Fatal(h)
	}
}

func TestIgnoreAndCloneRoot(t *testing.T) {
	c := &Config{Ignore: []string{"github:alice/old-*", "codeberg:*/scratch"}, ScanRoots: []string{"~/src"}}
	if !c.Ignored("github.com:alice/old-blog") || !c.Ignored("codeberg.org:bob/scratch") || c.Ignored("github.com:alice/new") {
		t.Fatal("ignore patterns wrong")
	}
	if c.CloneRoot() != "~/src" {
		t.Fatal(c.CloneRoot())
	}
	c.CloneDir = "~/clones"
	if c.CloneRoot() != "~/clones" {
		t.Fatal(c.CloneRoot())
	}
}

func TestMirrorPrivate(t *testing.T) {
	c := &Config{}
	if !c.MirrorPrivate(true) || c.MirrorPrivate(false) {
		t.Fatal("default should follow the source")
	}
	c.MirrorVisibility = "private"
	if !c.MirrorPrivate(false) {
		t.Fatal("private setting ignored")
	}
}
