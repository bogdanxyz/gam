// Package localscan finds local clones on disk and maps their remotes to
// repo keys of the form "<host>:<owner>/<name>" (lower-case).
package localscan

import (
	"context"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gam/internal/gitstore"
)

// Clone is one local clone with the remote that points at a repo.
type Clone struct {
	Path   string
	Remote string
}

// Index maps repo key → clones (in scan order; first one wins).
type Index map[string][]Clone

// KeyFromURL normalises an SSH or HTTPS remote URL to a repo key.
func KeyFromURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	var host, path string
	switch {
	case strings.Contains(raw, "://"):
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "file" || u.Hostname() == "" {
			return "", false
		}
		host, path = u.Hostname(), u.Path
	default:
		// scp-like: [user@]host:path
		i := strings.Index(raw, ":")
		if i <= 0 || strings.Contains(raw[:i], "/") {
			return "", false
		}
		host = raw[:i]
		if at := strings.LastIndex(host, "@"); at >= 0 {
			host = host[at+1:]
		}
		path = raw[i+1:]
	}
	path = strings.Trim(path, "/")
	path = strings.TrimSuffix(path, ".git")
	path = strings.Trim(path, "/")
	if host == "" || !strings.Contains(path, "/") {
		return "", false
	}
	return strings.ToLower(host) + ":" + strings.ToLower(path), true
}

// Scan walks roots up to depth directory levels below each root, stopping at
// the first git repo on each path, and indexes every remote of every clone.
func Scan(roots []string, depth int) (Index, error) {
	idx := Index{}
	for _, root := range roots {
		root = ExpandHome(root)
		if _, err := os.Stat(root); err != nil {
			continue
		}
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return fs.SkipDir
			}
			if !d.IsDir() {
				return nil
			}
			if d.Name() == ".git" || (p != root && strings.HasPrefix(d.Name(), ".")) {
				return fs.SkipDir
			}
			rel, _ := filepath.Rel(root, p)
			level := 0
			if rel != "." {
				level = strings.Count(rel, string(filepath.Separator)) + 1
			}
			if _, err := os.Stat(filepath.Join(p, ".git")); err == nil {
				addClone(idx, p)
				return fs.SkipDir
			}
			if level >= depth {
				return fs.SkipDir
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return idx, nil
}

func addClone(idx Index, path string) {
	remotes, err := gitstore.Remotes(context.Background(), path)
	if err != nil {
		return
	}
	names := make([]string, 0, len(remotes))
	for n := range remotes {
		names = append(names, n)
	}
	// origin first, then alphabetical, so the preferred remote is stable.
	sort.Slice(names, func(i, j int) bool {
		if (names[i] == "origin") != (names[j] == "origin") {
			return names[i] == "origin"
		}
		return names[i] < names[j]
	})
	for _, n := range names {
		if key, ok := KeyFromURL(remotes[n]); ok {
			if already(idx[key], path) {
				continue
			}
			idx[key] = append(idx[key], Clone{Path: path, Remote: n})
		}
	}
}

func already(cs []Clone, path string) bool {
	for _, c := range cs {
		if c.Path == path {
			return true
		}
	}
	return false
}

// ExpandHome replaces a leading ~ with the user's home directory.
func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}
