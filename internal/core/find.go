package core

import (
	"fmt"
	"sort"
	"strings"

	"gam/internal/config"
	"gam/internal/gitstore"
	"gam/internal/hosts"
)

// AllRepos returns every known repo across accounts, in account order.
func (e *Engine) AllRepos() []hosts.Repo {
	var out []hosts.Repo
	for _, a := range e.Cfg.Accounts {
		out = append(out, e.Repos(a.ID)...)
	}
	return out
}

// FindRepo resolves a repo from what a user types: a full key
// ("github.com:alice/foo", "github:alice/foo"), "owner/name" or just "name".
// Ambiguous specs list the candidates.
func (e *Engine) FindRepo(spec string) (hosts.Repo, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return hosts.Repo{}, fmt.Errorf("no repo given")
	}
	key := config.NormalizeRepoKey(spec)
	if r, ok := e.Repo(key); ok {
		return r, nil
	}
	low := strings.ToLower(spec)
	var hits []hosts.Repo
	for _, r := range e.AllRepos() {
		_, path, _ := strings.Cut(r.Key, ":")
		if path == low || strings.ToLower(r.Name) == low {
			hits = append(hits, r)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return hosts.Repo{}, fmt.Errorf("no repo matches %q (try `gam status` to list them)", spec)
	}
	keys := make([]string, len(hits))
	for i, r := range hits {
		keys[i] = r.Key
	}
	sort.Strings(keys)
	return hosts.Repo{}, fmt.Errorf("%q is ambiguous: %s", spec, strings.Join(keys, ", "))
}

// FindBranch resolves "repo@branch". A missing @branch means the default branch.
func (e *Engine) FindBranch(spec string) (hosts.Repo, string, error) {
	repoSpec, branch, hasBranch := strings.Cut(spec, "@")
	r, err := e.FindRepo(repoSpec)
	if err != nil {
		return r, "", err
	}
	if !hasBranch || branch == "" {
		branch = r.DefaultBranch
	}
	return r, branch, nil
}

// Text renders a badge as plain text (no colour).
func (b Badge) Text() string {
	if !b.Has {
		return "—"
	}
	switch b.Rel.Kind {
	case gitstore.Same:
		return "✓"
	case gitstore.Ahead:
		return fmt.Sprintf("↑%d", b.Rel.Ahead)
	case gitstore.Behind:
		return fmt.Sprintf("↓%d", b.Rel.Behind)
	case gitstore.Diverged:
		return fmt.Sprintf("⚠%d/%d", b.Rel.Ahead, b.Rel.Behind)
	case gitstore.OtherMissing, gitstore.SelfMissing:
		return "+"
	}
	return "—"
}

// Word renders a badge as a word for JSON and scripts.
func (b Badge) Word() string {
	if !b.Has {
		return "none"
	}
	switch b.Rel.Kind {
	case gitstore.Same:
		return "same"
	case gitstore.Ahead:
		return "ahead"
	case gitstore.Behind:
		return "behind"
	case gitstore.Diverged:
		return "diverged"
	case gitstore.OtherMissing, gitstore.SelfMissing:
		return "missing"
	}
	return "none"
}
