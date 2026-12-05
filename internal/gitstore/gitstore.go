// Package gitstore runs git against bare cache stores: one store per mirror
// group, with every member repo fetched into its own ref namespace
// (refs/gam/<ns>/heads/*). See docs/adr/0002 and 0003.
package gitstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Cred authenticates remote git operations. A nil *Cred means "use no
// injected credentials" (local paths, or the user's own git setup).
type Cred struct {
	User  string
	Token string
}

const credHelper = `!f() { test "$1" = get || exit 0; printf 'username=%s\npassword=%s\n' "$GAM_GIT_USER" "$GAM_GIT_TOKEN"; }; f`

// credArgs disables the user's credential helpers and installs one that reads
// the token from the environment, so the token never appears in argv.
func credArgs(c *Cred) []string {
	if c == nil {
		return nil
	}
	return []string{"-c", "credential.helper=", "-c", "credential.helper=" + credHelper}
}

func credEnv(c *Cred) []string {
	if c == nil {
		return nil
	}
	return []string{"GAM_GIT_USER=" + c.User, "GAM_GIT_TOKEN=" + c.Token}
}

// GitError is a failed git invocation with its stderr.
type GitError struct {
	Args   []string
	Stderr string
	Err    error
}

func (e *GitError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		msg = e.Err.Error()
	}
	return "git " + firstArg(e.Args) + ": " + msg
}

func (e *GitError) Unwrap() error { return e.Err }

func firstArg(a []string) string {
	for _, s := range a {
		if !strings.HasPrefix(s, "-") && !strings.Contains(s, "=") {
			return s
		}
	}
	return ""
}

func run(ctx context.Context, dir string, cred *Cred, stdin io.Reader, args ...string) (string, error) {
	full := append(credArgs(cred), args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Dir = dir
	cmd.Stdin = stdin
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	cmd.Env = append(cmd.Env, credEnv(cred)...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return out.String(), &GitError{Args: args, Stderr: errb.String(), Err: err}
	}
	return out.String(), nil
}

// Store is a bare cache repo. All operations on one store are serialised.
type Store struct {
	Path string
	mu   sync.Mutex
}

// Open opens or creates the bare store at path.
func Open(path string) (*Store, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return nil, err
		}
		if _, err := run(context.Background(), path, nil, nil, "init", "-q", "--bare"); err != nil {
			return nil, err
		}
	}
	return &Store{Path: path}, nil
}

func (s *Store) git(ctx context.Context, cred *Cred, args ...string) (string, error) {
	return run(ctx, s.Path, cred, nil, args...)
}

func nsRef(ns, branch string) string { return "refs/gam/" + ns + "/heads/" + branch }

// FetchAll mirrors every branch of url into namespace ns, pruning deleted ones.
func (s *Store) FetchAll(ctx context.Context, url, ns string, cred *Cred) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.git(ctx, cred, "fetch", "-q", "--prune", "--no-tags", url,
		"+refs/heads/*:"+nsRef(ns, "*"))
	return err
}

// FetchBranch fetches a single branch of url into namespace ns.
func (s *Store) FetchBranch(ctx context.Context, url, ns, branch string, cred *Cred) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.git(ctx, cred, "fetch", "-q", "--no-tags", url,
		"+refs/heads/"+branch+":"+nsRef(ns, branch))
	return err
}

// BranchRef is a branch as last fetched into the store.
type BranchRef struct {
	Name string
	SHA  string
	Time time.Time
}

// Branches lists the branches cached under ns (no network).
func (s *Store) Branches(ctx context.Context, ns string) ([]BranchRef, error) {
	prefix := "refs/gam/" + ns + "/heads/"
	out, err := s.git(ctx, nil, "for-each-ref",
		"--format=%(refname)%00%(objectname)%00%(committerdate:unix)", prefix)
	if err != nil {
		return nil, err
	}
	var res []BranchRef
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\x00")
		if len(f) != 3 {
			continue
		}
		sec, _ := strconv.ParseInt(f[2], 10, 64)
		res = append(res, BranchRef{Name: strings.TrimPrefix(f[0], prefix), SHA: f[1], Time: time.Unix(sec, 0)})
	}
	return res, nil
}

// SHA returns the cached commit of ns/branch.
func (s *Store) SHA(ctx context.Context, ns, branch string) (string, bool, error) {
	out, err := s.git(ctx, nil, "for-each-ref", "--format=%(objectname)", nsRef(ns, branch))
	if err != nil {
		return "", false, err
	}
	sha := strings.TrimSpace(out)
	return sha, sha != "", nil
}

// RelKind classifies how one side's branch relates to the other side's.
type RelKind int

const (
	Same RelKind = iota
	Ahead
	Behind
	Diverged
	OtherMissing // branch exists on self only
	SelfMissing  // branch exists on other only
	BothMissing
)

// Relation is the sync status of self relative to other.
type Relation struct {
	Kind   RelKind
	Ahead  int // commits on self not on other
	Behind int // commits on other not on self
}

// Relate compares selfNS/branch with otherNS/branch using cached refs.
func (s *Store) Relate(ctx context.Context, selfNS, otherNS, branch string) (Relation, error) {
	a, aok, err := s.SHA(ctx, selfNS, branch)
	if err != nil {
		return Relation{}, err
	}
	b, bok, err := s.SHA(ctx, otherNS, branch)
	if err != nil {
		return Relation{}, err
	}
	switch {
	case !aok && !bok:
		return Relation{Kind: BothMissing}, nil
	case !bok:
		return Relation{Kind: OtherMissing}, nil
	case !aok:
		return Relation{Kind: SelfMissing}, nil
	}
	return s.RelateSHAs(ctx, a, b)
}

// RelateSHAs compares two commits present in the store.
func (s *Store) RelateSHAs(ctx context.Context, a, b string) (Relation, error) {
	if a == b {
		return Relation{Kind: Same}, nil
	}
	out, err := s.git(ctx, nil, "rev-list", "--left-right", "--count", a+"..."+b)
	if err != nil {
		return Relation{}, err
	}
	f := strings.Fields(out)
	if len(f) != 2 {
		return Relation{}, fmt.Errorf("unexpected rev-list output %q", out)
	}
	ahead, _ := strconv.Atoi(f[0])
	behind, _ := strconv.Atoi(f[1])
	r := Relation{Ahead: ahead, Behind: behind}
	switch {
	case ahead > 0 && behind > 0:
		r.Kind = Diverged
	case ahead > 0:
		r.Kind = Ahead
	case behind > 0:
		r.Kind = Behind
	default:
		r.Kind = Same
	}
	return r, nil
}

// ErrNotFastForward is returned when the target is not an ancestor of the source.
var ErrNotFastForward = errors.New("not a fast-forward")

// FastForward moves dstBranch on the remote at dstURL to srcSHA, which must
// already be in the store. dstNS is the namespace the target remote is cached
// under; it is used for the ancestry check and updated after the push.
func (s *Store) FastForward(ctx context.Context, srcSHA, dstNS, dstURL, dstBranch string, cred *Cred) error {
	cur, ok, err := s.SHA(ctx, dstNS, dstBranch)
	if err != nil {
		return err
	}
	if ok {
		if cur == srcSHA {
			return nil
		}
		rel, err := s.RelateSHAs(ctx, srcSHA, cur)
		if err != nil {
			return err
		}
		if rel.Kind != Ahead {
			return fmt.Errorf("%w: %s has %d commit(s) the source lacks", ErrNotFastForward, dstBranch, rel.Behind)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Plain push of an explicit SHA: the server rejects anything non-fast-forward.
	if _, err := s.git(ctx, cred, "push", "-q", dstURL, srcSHA+":refs/heads/"+dstBranch); err != nil {
		return err
	}
	_, err = s.git(ctx, nil, "update-ref", nsRef(dstNS, dstBranch), srcSHA)
	return err
}

// PushLocal pushes branch from a local clone to one of its remotes using the
// user's own git configuration. SSH runs in batch mode so it can't prompt.
func PushLocal(ctx context.Context, clone, remote, branch string) error {
	cmd := exec.CommandContext(ctx, "git", "push", "-q", remote, "refs/heads/"+branch+":refs/heads/"+branch)
	cmd.Dir = clone
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return &GitError{Args: []string{"push"}, Stderr: errb.String(), Err: err}
	}
	return nil
}

// Remotes returns name→URL for every remote of a local clone.
func Remotes(ctx context.Context, clone string) (map[string]string, error) {
	out, err := run(ctx, clone, nil, nil, "config", "--get-regexp", `^remote\..*\.url$`)
	if err != nil {
		var ge *GitError
		if errors.As(err, &ge) && strings.TrimSpace(ge.Stderr) == "" {
			return map[string]string{}, nil // no remotes
		}
		return nil, err
	}
	res := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		k, v, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(k, "remote."), ".url")
		res[name] = v
	}
	return res, nil
}
