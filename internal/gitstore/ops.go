package gitstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Commit is one line of history.
type Commit struct {
	SHA     string
	Subject string
	Author  string
	Time    time.Time
}

// Log lists up to max commits reachable from to but not from (newest first).
// An empty from lists to's own history.
func (s *Store) Log(ctx context.Context, from, to string, max int) ([]Commit, error) {
	args := []string{"log", "--format=%H%x00%s%x00%an%x00%ct", "-n", strconv.Itoa(max), to}
	if from != "" {
		args = append(args, "^"+from)
	}
	out, err := s.git(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	var res []Commit
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "\x00")
		if len(f) != 4 {
			continue
		}
		sec, _ := strconv.ParseInt(f[3], 10, 64)
		res = append(res, Commit{SHA: f[0], Subject: f[1], Author: f[2], Time: time.Unix(sec, 0)})
	}
	return res, nil
}

// ErrBranchExists is returned when creating a branch that is already there.
var ErrBranchExists = errors.New("branch already exists")

// CreateRemoteBranch creates branch at sha on the remote. It refuses if the
// cached namespace already has the branch; the caller should fetch first.
func (s *Store) CreateRemoteBranch(ctx context.Context, sha, ns, url, branch string, cred *Cred) error {
	if _, ok, err := s.SHA(ctx, ns, branch); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("%w: %s", ErrBranchExists, branch)
	}
	if out, err := s.git(ctx, nil, "check-ref-format", "--branch", branch); err != nil {
		return fmt.Errorf("invalid branch name %q%s", branch, out)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.git(ctx, cred, "push", "-q", url, sha+":refs/heads/"+branch); err != nil {
		return err
	}
	_, err := s.git(ctx, nil, "update-ref", nsRef(ns, branch), sha)
	return err
}

// DeleteRemoteBranch deletes branch on the remote and from the cache.
func (s *Store) DeleteRemoteBranch(ctx context.Context, ns, url, branch string, cred *Cred) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.git(ctx, cred, "push", "-q", url, ":refs/heads/"+branch); err != nil {
		return err
	}
	_, err := s.git(ctx, nil, "update-ref", "-d", nsRef(ns, branch))
	return err
}

// Clone clones url into dest. With useGamHelper the clone is configured to
// get HTTPS credentials from `gam credential`, so later pushes just work.
func Clone(ctx context.Context, url, dest string, cred *Cred, useGamHelper bool) error {
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("%s already exists", dest)
	}
	if _, err := run(ctx, "", cred, nil, "clone", "-q", url, dest); err != nil {
		return err
	}
	if !useGamHelper {
		return nil
	}
	for _, args := range [][]string{
		{"config", "credential.helper", ""},
		{"config", "--add", "credential.helper", "!gam credential"},
		{"config", "credential.useHttpPath", "true"},
	} {
		if _, err := run(ctx, dest, nil, nil, args...); err != nil {
			return err
		}
	}
	return nil
}

// userGit runs git in a local clone with the user's own config, but never
// lets it prompt (that would fight the TUI for the terminal).
func userGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), &GitError{Args: args, Stderr: errb.String(), Err: err}
	}
	return out.String(), nil
}

// CurrentBranch returns the checked-out branch of a clone ("" if detached).
func CurrentBranch(ctx context.Context, clone string) string {
	out, err := userGit(ctx, clone, "symbolic-ref", "-q", "--short", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// PullFF fast-forwards branch in a local clone from remote. A checked-out
// branch is updated with `pull --ff-only` (keeping uncommitted work safe);
// any other branch is updated in place without touching the work tree.
func PullFF(ctx context.Context, clone, remote, branch string) error {
	if CurrentBranch(ctx, clone) == branch {
		_, err := userGit(ctx, clone, "pull", "-q", "--ff-only", "--no-rebase", remote, branch)
		return err
	}
	// "b:b" without "+" refuses non-fast-forward updates.
	_, err := userGit(ctx, clone, "fetch", "-q", remote, "refs/heads/"+branch+":refs/heads/"+branch)
	return err
}
