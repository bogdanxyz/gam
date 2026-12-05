// Package config loads and saves ~/.config/gam/config.toml. It never holds tokens.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

const (
	KindGitHub = "github"
	KindGitLab = "gitlab"
	KindGitea  = "gitea" // Gitea, Forgejo, Codeberg
)

// Kinds lists every supported host kind.
var Kinds = []string{KindGitHub, KindGitLab, KindGitea}

// Repo scopes for Account.Include.
const (
	IncludeOwned = "owned" // repos the account owns (default)
	IncludeAll   = "all"   // plus collaborator, organisation and group repos
)

// Account is one signed-in identity on a host.
type Account struct {
	ID      string `toml:"id"`       // "<host>/<user>"
	Kind    string `toml:"kind"`     // github | gitlab | gitea
	BaseURL string `toml:"base_url"` // https://github.com, https://gitlab.example.com
	User    string `toml:"user"`
	Auth    string `toml:"auth"`              // oauth | token
	Include string `toml:"include,omitempty"` // owned (default) | all
}

// Host is the account's host name, e.g. "github.com".
func (a Account) Host() string { return HostOf(a.BaseURL) }

// HostOf returns the lower-case host name of a base URL.
func HostOf(base string) string {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return strings.ToLower(base)
	}
	return strings.ToLower(u.Hostname())
}

// Mirror pairs repos whose names differ, by repo key "<host>:<owner>/<name>".
type Mirror struct {
	Repos []string `toml:"repos"`
}

// Config is the whole config file.
type Config struct {
	ScanRoots []string          `toml:"scan_roots"`
	OAuth     map[string]string `toml:"oauth"` // host → OAuth client ID
	Accounts  []Account         `toml:"account"`
	Mirrors   []Mirror          `toml:"mirror"`
	Local     map[string]string `toml:"local"`               // repo key → clone path
	Ignore    []string          `toml:"ignore,omitempty"`    // glob patterns on repo keys to hide
	CloneDir  string            `toml:"clone_dir,omitempty"` // where `c` clones to (default: first scan root)

	// Settings (also editable from the TUI with S).
	ShowHidden       bool   `toml:"show_hidden,omitempty"`       // show archived repos and forks by default
	FetchOnStart     bool   `toml:"fetch_on_start,omitempty"`    // fetch every repo when gam opens
	HideHints        bool   `toml:"hide_hints,omitempty"`        // hide the hotkey legend
	MirrorVisibility string `toml:"mirror_visibility,omitempty"` // "" (same as source) | private | public
}

// MirrorPrivate decides the visibility of a new mirror of a repo.
func (c *Config) MirrorPrivate(sourcePrivate bool) bool {
	switch c.MirrorVisibility {
	case "private":
		return true
	case "public":
		return false
	}
	return sourcePrivate
}

// Ignored reports whether a repo key matches one of the ignore patterns.
func (c *Config) Ignored(key string) bool {
	for _, pat := range c.Ignore {
		if ok, _ := path.Match(NormalizeRepoKey(pat), key); ok {
			return true
		}
	}
	return false
}

// CloneRoot is the directory new clones go into.
func (c *Config) CloneRoot() string {
	if c.CloneDir != "" {
		return c.CloneDir
	}
	if len(c.ScanRoots) > 0 {
		return c.ScanRoots[0]
	}
	return "~/Projects"
}

// DefaultPath is $XDG_CONFIG_HOME/gam/config.toml.
func DefaultPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(dir, "gam", "config.toml")
}

// DefaultCacheDir is $XDG_CACHE_HOME/gam.
func DefaultCacheDir() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = filepath.Join(os.Getenv("HOME"), ".cache")
	}
	return filepath.Join(dir, "gam")
}

// Load reads path; a missing file yields defaults.
func Load(path string) (*Config, error) {
	c := &Config{}
	if _, err := toml.DecodeFile(path, c); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(c.ScanRoots) == 0 {
		c.ScanRoots = []string{"~/Projects"}
	}
	if c.OAuth == nil {
		c.OAuth = map[string]string{}
	}
	if c.Local == nil {
		c.Local = map[string]string{}
	}
	for i := range c.Mirrors {
		for j, k := range c.Mirrors[i].Repos {
			c.Mirrors[i].Repos[j] = NormalizeRepoKey(k)
		}
	}
	local := map[string]string{}
	for k, v := range c.Local {
		local[NormalizeRepoKey(k)] = v
	}
	c.Local = local
	return c, nil
}

// Save writes the config atomically with 0600 permissions.
func (c *Config) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteString("# gam configuration — tokens are stored in your keyring, never here.\n")
	if err := toml.NewEncoder(&buf).Encode(c); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Upsert adds or replaces the account with the same ID.
func (c *Config) Upsert(a Account) {
	for i := range c.Accounts {
		if c.Accounts[i].ID == a.ID {
			c.Accounts[i] = a
			return
		}
	}
	c.Accounts = append(c.Accounts, a)
}

// Remove deletes the account with id and reports whether it existed.
func (c *Config) Remove(id string) bool {
	for i := range c.Accounts {
		if c.Accounts[i].ID == id {
			c.Accounts = append(c.Accounts[:i], c.Accounts[i+1:]...)
			return true
		}
	}
	return false
}

// NormalizeRepoKey lower-cases a key and expands the "github:"/"gitlab:" aliases.
func NormalizeRepoKey(k string) string {
	k = strings.ToLower(strings.TrimSpace(k))
	switch {
	case strings.HasPrefix(k, "github:"):
		k = "github.com:" + strings.TrimPrefix(k, "github:")
	case strings.HasPrefix(k, "gitlab:"):
		k = "gitlab.com:" + strings.TrimPrefix(k, "gitlab:")
	case strings.HasPrefix(k, "codeberg:"):
		k = "codeberg.org:" + strings.TrimPrefix(k, "codeberg:")
	}
	return k
}

// DefaultBaseURL returns the public instance for a kind.
func DefaultBaseURL(kind string) string {
	switch kind {
	case KindGitLab:
		return "https://gitlab.com"
	case KindGitea:
		return "https://codeberg.org"
	}
	return "https://github.com"
}
