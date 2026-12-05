package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gam/internal/config"
	"gam/internal/gitstore"
	"gam/internal/hosts"
	"gam/internal/localscan"
)

// AccountOf returns the account a repo belongs to.
func (e *Engine) AccountOf(r hosts.Repo) (config.Account, bool) { return e.account(r.AccountID) }

// ---- batches (sync a whole repo) -----------------------------------------

// Batch is several actions confirmed and run together.
type Batch struct {
	Title   string
	Actions []*Action
	Skipped []string // human-readable reasons for branches left alone
}

// PlanSync plans bringing every branch of r and its mirror level: each branch
// that is ahead or missing on one side is copied to the other. Diverged
// branches are skipped and reported.
func (e *Engine) PlanSync(ctx context.Context, r hosts.Repo) (*Batch, error) {
	m, ok := e.Mirror(r)
	if !ok {
		return nil, refused("%s has no mirror — press M to create one", r.Key)
	}
	var fe *FetchError
	if err := e.Fetch(ctx, r); errors.As(err, &fe) && (fe.Main != nil || fe.Side != nil) {
		if fe.Main != nil {
			return nil, fe.Main
		}
		if !e.Fresh(m) {
			return nil, fe.Side
		}
	}
	s, err := e.store(r)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, ns := range []string{repoNS(r), repoNS(m)} {
		bs, err := s.Branches(ctx, ns)
		if err != nil {
			return nil, err
		}
		for _, b := range bs {
			names[b.Name] = true
		}
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)

	b := &Batch{Title: fmt.Sprintf("Sync %s ⇄ %s", r.Key, m.Key)}
	for _, name := range sorted {
		rel, err := s.Relate(ctx, repoNS(r), repoNS(m), name)
		if err != nil {
			return nil, err
		}
		mine, _, _ := s.SHA(ctx, repoNS(r), name)
		theirs, _, _ := s.SHA(ctx, repoNS(m), name)
		switch rel.Kind {
		case gitstore.Ahead, gitstore.OtherMissing:
			b.Actions = append(b.Actions, &Action{Kind: RemoteFF, From: r.Key + "@" + name, To: m.Key + "@" + name,
				SrcSHA: mine, DstSHA: theirs, Count: rel.Ahead, store: s, dst: m, dstBranch: name, touch: []hosts.Repo{r, m}})
		case gitstore.Behind, gitstore.SelfMissing:
			b.Actions = append(b.Actions, &Action{Kind: RemoteFF, From: m.Key + "@" + name, To: r.Key + "@" + name,
				SrcSHA: theirs, DstSHA: mine, Count: rel.Behind, store: s, dst: r, dstBranch: name, touch: []hosts.Repo{r, m}})
		case gitstore.Diverged:
			b.Skipped = append(b.Skipped, fmt.Sprintf("%s diverged (%d vs %d commits)", name, rel.Ahead, rel.Behind))
		}
	}
	if len(b.Actions) == 0 {
		if len(b.Skipped) > 0 {
			return nil, refused("nothing safe to sync: %s", strings.Join(b.Skipped, "; "))
		}
		return nil, refused("%s and %s are already in sync", r.Key, m.Key)
	}
	return b, nil
}

// BatchResult reports how a batch went.
type BatchResult struct {
	Done   int
	Failed []string
}

// ExecuteBatch runs every action, continuing past failures, then refreshes
// each touched repo once.
func (e *Engine) ExecuteBatch(ctx context.Context, b *Batch) (BatchResult, error) {
	var res BatchResult
	var touch []hosts.Repo
	for _, a := range b.Actions {
		if err := e.run(ctx, a); err != nil {
			res.Failed = append(res.Failed, a.To+": "+err.Error())
			continue
		}
		res.Done++
		touch = append(touch, a.touch...)
	}
	err := e.refetch(ctx, touch)
	if len(res.Failed) > 0 {
		return res, fmt.Errorf("%d of %d failed: %s", len(res.Failed), len(b.Actions), strings.Join(res.Failed, "; "))
	}
	return res, err
}

// Touched lists every repo a batch affects.
func (b *Batch) Touched() []hosts.Repo {
	var out []hosts.Repo
	for _, a := range b.Actions {
		out = append(out, a.touch...)
	}
	return out
}

// ---- creating a mirror ------------------------------------------------------

// MirrorTargets lists accounts that could host a new mirror of r: every other
// account that doesn't already have a repo in r's mirror group.
func (e *Engine) MirrorTargets(r hosts.Repo) []config.Account {
	g := e.groupKey(r)
	var out []config.Account
	for _, a := range e.Cfg.Accounts {
		if a.ID == r.AccountID {
			continue
		}
		taken := false
		for _, o := range e.Repos(a.ID) {
			if e.groupKey(o) == g {
				taken = true
			}
		}
		if !taken {
			out = append(out, a)
		}
	}
	return out
}

// CreateMirror creates a repo named like r on acctID (private if r is) and
// pushes every branch of r to it. It returns the new repo.
func (e *Engine) CreateMirror(ctx context.Context, r hosts.Repo, acctID string) (hosts.Repo, BatchResult, error) {
	a, ok := e.account(acctID)
	if !ok {
		return hosts.Repo{}, BatchResult{}, fmt.Errorf("unknown account %s", acctID)
	}
	nr, err := e.NewClient(a, e.tokenFunc(a)).CreateRepo(ctx, hosts.NewRepo{
		Name: r.Name, Private: e.Cfg.MirrorPrivate(r.Private), Description: "Mirror of " + r.Key,
	})
	if err != nil {
		return hosts.Repo{}, BatchResult{}, err
	}
	if nr.AccountID == "" {
		nr.AccountID = acctID
	}
	if nr.DefaultBranch == "" {
		nr.DefaultBranch = r.DefaultBranch
	}
	e.mu.Lock()
	e.setReposLocked(acctID, append(append([]hosts.Repo(nil), e.repos[acctID]...), nr))
	e.saveCacheLocked()
	e.mu.Unlock()

	b, err := e.PlanSync(ctx, r)
	var re *RefusedError
	if errors.As(err, &re) {
		return nr, BatchResult{}, nil // empty source repo: nothing to push
	}
	if err != nil {
		return nr, BatchResult{}, err
	}
	res, err := e.ExecuteBatch(ctx, b)
	return nr, res, err
}

// ---- local clones -----------------------------------------------------------

// CloneDest is where Clone would put r.
func (e *Engine) CloneDest(r hosts.Repo) string {
	return filepath.Join(localscan.ExpandHome(e.Cfg.CloneRoot()), r.Name)
}

// Clone clones r over HTTPS into the clone root, configured to authenticate
// through `gam credential`, and registers it as r's local clone.
func (e *Engine) Clone(ctx context.Context, r hosts.Repo) (string, error) {
	dest := e.CloneDest(r)
	if _, err := os.Stat(dest); err == nil {
		return "", refused("%s already exists", dest)
	}
	c, err := e.cred(ctx, r)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	if err := gitstore.Clone(ctx, r.CloneURL, dest, c, true); err != nil {
		return "", err
	}
	e.mu.Lock()
	cl := append([]localscan.Clone{{Path: dest, Remote: "origin"}}, e.local[r.Key]...)
	e.local[r.Key] = cl
	e.mu.Unlock()
	_ = e.Fetch(ctx, r)
	return dest, nil
}

// PlanPull plans fast-forwarding the local clone's branch from r.
func (e *Engine) PlanPull(ctx context.Context, r hosts.Repo, branch string) (*Action, error) {
	cl := e.Clones(r)
	if len(cl) == 0 {
		return nil, refused("%s has no local clone — press c to clone it", r.Key)
	}
	var fe *FetchError
	if err := e.Fetch(ctx, r); errors.As(err, &fe) && fe.Main != nil {
		return nil, fe.Main
	}
	s, err := e.store(r)
	if err != nil {
		return nil, err
	}
	c := cl[0]
	rel, err := s.Relate(ctx, localNS(c.Path), repoNS(r), branch)
	if err != nil {
		return nil, err
	}
	remote, _, _ := s.SHA(ctx, repoNS(r), branch)
	local, _, _ := s.SHA(ctx, localNS(c.Path), branch)
	a := &Action{Kind: LocalPull, From: r.Key + "@" + branch, To: "local " + tildePath(c.Path) + "@" + branch,
		SrcSHA: remote, DstSHA: local, Count: rel.Behind, dst: r, dstBranch: branch, clone: c, touch: []hosts.Repo{r}}
	switch rel.Kind {
	case gitstore.Behind, gitstore.SelfMissing:
		if gitstore.CurrentBranch(ctx, c.Path) == branch {
			a.Note = "This branch is checked out; uncommitted changes are kept (git pull --ff-only)."
		}
		return a, nil
	case gitstore.Same:
		return nil, refused("your local %s is already up to date", branch)
	case gitstore.Ahead:
		return nil, refused("your local %s is ahead — press p to push it instead", branch)
	case gitstore.Diverged:
		return nil, refused("your local %s has diverged (%d vs %d commits) — resolve it in a terminal", branch, rel.Ahead, rel.Behind)
	}
	return nil, refused("%s@%s does not exist", r.Key, branch)
}

func tildePath(p string) string {
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, h+"/") {
		return "~" + strings.TrimPrefix(p, h)
	}
	return p
}

// ---- branch create / delete -------------------------------------------------

// CreateBranch creates newName on r at the commit fromBranch points to.
func (e *Engine) CreateBranch(ctx context.Context, r hosts.Repo, fromBranch, newName string) error {
	newName = strings.TrimSpace(newName)
	if newName == "" {
		return refused("branch name is empty")
	}
	var fe *FetchError
	if err := e.Fetch(ctx, r); errors.As(err, &fe) && fe.Main != nil {
		return fe.Main
	}
	s, err := e.store(r)
	if err != nil {
		return err
	}
	sha, ok, err := s.SHA(ctx, repoNS(r), fromBranch)
	if err != nil {
		return err
	}
	if !ok {
		return refused("%s@%s no longer exists", r.Key, fromBranch)
	}
	c, err := e.cred(ctx, r)
	if err != nil {
		return err
	}
	if err := s.CreateRemoteBranch(ctx, sha, repoNS(r), r.CloneURL, newName, c); err != nil {
		if errors.Is(err, gitstore.ErrBranchExists) {
			return refused("%s@%s already exists", r.Key, newName)
		}
		return err
	}
	return e.refetch(ctx, []hosts.Repo{r})
}

// PlanDelete plans deleting branch on r. The default branch is refused, and
// the dialog warns when commits would only survive in other copies.
func (e *Engine) PlanDelete(ctx context.Context, r hosts.Repo, branch string) (*Action, error) {
	if branch == r.DefaultBranch {
		return nil, refused("%s is the default branch — gam won't delete it", branch)
	}
	var fe *FetchError
	if err := e.Fetch(ctx, r); errors.As(err, &fe) && fe.Main != nil {
		return nil, fe.Main
	}
	s, err := e.store(r)
	if err != nil {
		return nil, err
	}
	sha, ok, err := s.SHA(ctx, repoNS(r), branch)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, refused("%s@%s no longer exists", r.Key, branch)
	}
	a := &Action{Kind: DeleteRemote, To: r.Key + "@" + branch, DstSHA: sha, store: s, dst: r, dstBranch: branch, touch: []hosts.Repo{r}}
	if def, ok, _ := s.SHA(ctx, repoNS(r), r.DefaultBranch); ok {
		if cs, err := s.Log(ctx, def, sha, 1000); err == nil && len(cs) > 0 {
			a.Count = len(cs)
			a.Note = fmt.Sprintf("%d commit(s) on this branch are not on %s.", len(cs), r.DefaultBranch)
		}
	}
	return a, nil
}

// ---- details ----------------------------------------------------------------

// Details is everything shown for one branch.
type Details struct {
	Repo       hosts.Repo
	Branch     BranchStatus
	Recent     []gitstore.Commit
	MirrorKey  string
	OnlyHere   []gitstore.Commit // commits here but not on the mirror
	OnlyMirror []gitstore.Commit // commits on the mirror but not here
	LocalPath  string
	OnlyLocal  []gitstore.Commit // commits in the local clone but not here
	OnlyRemote []gitstore.Commit // commits here but not in the local clone
	CheckedOut bool
}

// BranchDetails collects recent history and the commits that differ from the
// mirror and the local clone (cache only, no network).
func (e *Engine) BranchDetails(ctx context.Context, r hosts.Repo, branch string) (*Details, error) {
	s, err := e.store(r)
	if err != nil {
		return nil, err
	}
	bs, err := e.Branches(ctx, r)
	if err != nil {
		return nil, err
	}
	d := &Details{Repo: r}
	found := false
	for _, b := range bs {
		if b.Name == branch {
			d.Branch, found = b, true
		}
	}
	if !found {
		return nil, refused("%s@%s is not in the cache — press r to refresh", r.Key, branch)
	}
	sha := d.Branch.SHA
	if d.Recent, err = s.Log(ctx, "", sha, 10); err != nil {
		return nil, err
	}
	const max = 50
	if m, ok := e.Mirror(r); ok {
		d.MirrorKey = m.Key
		if other, ok, _ := s.SHA(ctx, repoNS(m), branch); ok {
			d.OnlyHere, _ = s.Log(ctx, other, sha, max)
			d.OnlyMirror, _ = s.Log(ctx, sha, other, max)
		}
	}
	if cl := e.Clones(r); len(cl) > 0 {
		d.LocalPath = cl[0].Path
		d.CheckedOut = gitstore.CurrentBranch(ctx, cl[0].Path) == branch
		if loc, ok, _ := s.SHA(ctx, localNS(cl[0].Path), branch); ok {
			d.OnlyLocal, _ = s.Log(ctx, sha, loc, max)
			d.OnlyRemote, _ = s.Log(ctx, loc, sha, max)
		}
	}
	return d, nil
}

// ---- repo-level summary -----------------------------------------------------

// Summary counts how many branches of a repo need attention (cache only).
type Summary struct {
	Branches  int
	OutOfSync int // branches with any ↑, ↓ or + badge
	Diverged  int
	Known     bool // the repo has been fetched at least once (ever)
}

// RepoSummary summarises r's cached branches.
func (e *Engine) RepoSummary(ctx context.Context, r hosts.Repo) Summary {
	bs, err := e.Branches(ctx, r)
	if err != nil || len(bs) == 0 {
		return Summary{}
	}
	sum := Summary{Branches: len(bs), Known: true}
	for _, b := range bs {
		if NeedsAttention(b) {
			sum.OutOfSync++
		}
		if b.Mirror.Rel.Kind == gitstore.Diverged || b.Local.Rel.Kind == gitstore.Diverged {
			sum.Diverged++
		}
	}
	return sum
}

// NeedsAttention reports whether a branch differs from its mirror or clone.
func NeedsAttention(b BranchStatus) bool {
	for _, bd := range []Badge{b.Mirror, b.Local} {
		if !bd.Has {
			continue
		}
		switch bd.Rel.Kind {
		case gitstore.Ahead, gitstore.Behind, gitstore.Diverged, gitstore.OtherMissing:
			return true
		}
	}
	// SelfMissing on the local badge (branch not checked out locally) is normal.
	return false
}

// Logf appends a timestamped line to ~/.cache/gam/gam.log (best effort).
func (e *Engine) Logf(format string, args ...any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	_ = os.MkdirAll(e.CacheDir, 0o700)
	f, err := os.OpenFile(filepath.Join(e.CacheDir, "gam.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s "+format+"\n", append([]any{time.Now().Format(time.RFC3339)}, args...)...)
}

// LogPath is where Logf writes.
func (e *Engine) LogPath() string { return filepath.Join(e.CacheDir, "gam.log") }

// SetPrivate changes r's visibility on its host and updates the cache.
func (e *Engine) SetPrivate(ctx context.Context, r hosts.Repo, private bool) error {
	a, ok := e.account(r.AccountID)
	if !ok {
		return fmt.Errorf("unknown account %s", r.AccountID)
	}
	if err := e.NewClient(a, e.tokenFunc(a)).SetPrivate(ctx, r, private); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	rs := e.repos[r.AccountID]
	for i := range rs {
		if rs[i].Key == r.Key {
			rs[i].Private = private
			e.byKey[r.Key] = rs[i]
		}
	}
	e.saveCacheLocked()
	return nil
}

// SaveConfig persists e.Cfg (set by the program; a no-op in tests).
func (e *Engine) SaveConfig() error {
	if e.Save == nil {
		return nil
	}
	return e.Save()
}
