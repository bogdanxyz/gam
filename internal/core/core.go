// Package core is gam's engine: it knows the accounts, their repos, how repos
// pair into mirror groups, the sync status of every branch, and how to plan
// and carry out pushes and merges. The TUI is a view over this package.
package core

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"gam/internal/config"
	"gam/internal/gitstore"
	"gam/internal/hosts"
	"gam/internal/localscan"
)

// TokenSource yields access tokens per account (auth.Source in production).
type TokenSource interface {
	Token(ctx context.Context, acct config.Account) (string, error)
}

// Engine holds all state shared by the UI.
type Engine struct {
	Cfg       *config.Config
	CacheDir  string
	Tokens    TokenSource
	NewClient func(config.Account, hosts.TokenFunc) hosts.Client
	ScanDepth int
	Save      func() error // writes Cfg back to disk; nil in tests

	mu      sync.Mutex
	repos   map[string][]hosts.Repo // account ID → repos
	byKey   map[string]hosts.Repo
	local   localscan.Index
	stores  map[string]*gitstore.Store
	fresh   map[string]bool // repo key → fetched this session
	fetchMu map[string]*sync.Mutex
	sem     chan struct{}
}

// New creates an engine. tokens may be nil only in tests that never touch the network.
func New(cfg *config.Config, cacheDir string, tokens TokenSource) *Engine {
	return &Engine{
		Cfg: cfg, CacheDir: cacheDir, Tokens: tokens, ScanDepth: 3,
		NewClient: func(a config.Account, t hosts.TokenFunc) hosts.Client { return hosts.New(a, t, nil) },
		repos:     map[string][]hosts.Repo{}, byKey: map[string]hosts.Repo{},
		local: localscan.Index{}, stores: map[string]*gitstore.Store{},
		fresh: map[string]bool{}, fetchMu: map[string]*sync.Mutex{},
		sem: make(chan struct{}, 4),
	}
}

// Accounts returns configured accounts in config order.
func (e *Engine) Accounts() []config.Account { return e.Cfg.Accounts }

func (e *Engine) account(id string) (config.Account, bool) {
	for _, a := range e.Cfg.Accounts {
		if a.ID == id {
			return a, true
		}
	}
	return config.Account{}, false
}

// ---- repo lists -----------------------------------------------------------

func (e *Engine) repoCachePath() string { return filepath.Join(e.CacheDir, "repos.json") }

// LoadCache restores repo lists from the last session (no network).
func (e *Engine) LoadCache() {
	b, err := os.ReadFile(e.repoCachePath())
	if err != nil {
		return
	}
	var m map[string][]hosts.Repo
	if json.Unmarshal(b, &m) != nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, a := range e.Cfg.Accounts {
		if rs, ok := m[a.ID]; ok {
			e.setReposLocked(a.ID, rs)
		}
	}
}

func (e *Engine) saveCacheLocked() {
	b, err := json.Marshal(e.repos)
	if err != nil {
		return
	}
	_ = os.MkdirAll(e.CacheDir, 0o700)
	tmp := e.repoCachePath() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, e.repoCachePath())
	}
}

func (e *Engine) setReposLocked(acctID string, rs []hosts.Repo) {
	for _, old := range e.repos[acctID] {
		delete(e.byKey, old.Key)
	}
	kept := rs[:0:0]
	for _, r := range rs {
		if !e.Cfg.Ignored(r.Key) {
			kept = append(kept, r)
		}
	}
	rs = kept
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].PushedAt.After(rs[j].PushedAt) })
	e.repos[acctID] = rs
	for _, r := range rs {
		e.byKey[r.Key] = r
	}
}

// Repos returns the known repos of an account, most recently pushed first.
func (e *Engine) Repos(acctID string) []hosts.Repo {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]hosts.Repo(nil), e.repos[acctID]...)
}

// Repo looks a repo up by key.
func (e *Engine) Repo(key string) (hosts.Repo, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.byKey[key]
	return r, ok
}

func (e *Engine) tokenFunc(a config.Account) hosts.TokenFunc {
	return func(ctx context.Context) (string, error) { return e.Tokens.Token(ctx, a) }
}

// RefreshRepos re-lists an account's owned repos from its host.
func (e *Engine) RefreshRepos(ctx context.Context, acctID string) error {
	a, ok := e.account(acctID)
	if !ok {
		return fmt.Errorf("unknown account %s", acctID)
	}
	rs, err := e.NewClient(a, e.tokenFunc(a)).ListRepos(ctx)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.setReposLocked(acctID, rs)
	e.saveCacheLocked()
	return nil
}

// ScanLocal rediscovers local clones.
func (e *Engine) ScanLocal() error {
	idx, err := localscan.Scan(e.Cfg.ScanRoots, e.ScanDepth)
	if err != nil {
		return err
	}
	// Manual mappings win: they go first.
	for key, path := range e.Cfg.Local {
		path = localscan.ExpandHome(path)
		remote := "origin"
		for _, c := range idx[key] {
			if c.Path == path {
				remote = c.Remote
			}
		}
		if rem, err := gitstore.Remotes(context.Background(), path); err == nil {
			for n, u := range rem {
				if k, ok := localscan.KeyFromURL(u); ok && k == key {
					remote = n
				}
			}
		}
		rest := []localscan.Clone{{Path: path, Remote: remote}}
		for _, c := range idx[key] {
			if c.Path != path {
				rest = append(rest, c)
			}
		}
		idx[key] = rest
	}
	e.mu.Lock()
	e.local = idx
	e.mu.Unlock()
	return nil
}

// Clones returns local clones of r; the first one is the one gam uses.
func (e *Engine) Clones(r hosts.Repo) []localscan.Clone {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.local[r.Key]
}

// ---- mirror groups --------------------------------------------------------

func (e *Engine) groupKey(r hosts.Repo) string {
	for _, m := range e.Cfg.Mirrors {
		for _, k := range m.Repos {
			if k == r.Key {
				return "m:" + m.Repos[0]
			}
		}
	}
	return "n:" + strings.ToLower(r.Name)
}

// Mirror returns the other repo in r's mirror group, preferring another host.
func (e *Engine) Mirror(r hosts.Repo) (hosts.Repo, bool) {
	g := e.groupKey(r)
	e.mu.Lock()
	var cands []hosts.Repo
	for _, o := range e.byKey {
		if o.Key != r.Key && e.groupKey(o) == g {
			cands = append(cands, o)
		}
	}
	e.mu.Unlock()
	if len(cands) == 0 {
		return hosts.Repo{}, false
	}
	host := hostOfKey(r.Key)
	sort.Slice(cands, func(i, j int) bool {
		ai, aj := hostOfKey(cands[i].Key) != host, hostOfKey(cands[j].Key) != host
		if ai != aj {
			return ai
		}
		return cands[i].Key < cands[j].Key
	})
	return cands[0], true
}

func hostOfKey(k string) string { h, _, _ := strings.Cut(k, ":"); return h }

var unsafeRef = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// safeName makes a readable, collision-free single ref/path component.
func safeName(s string) string {
	h := sha1.Sum([]byte(s))
	clean := strings.Trim(unsafeRef.ReplaceAllString(s, "_"), "_")
	if len(clean) > 60 {
		clean = clean[:60]
	}
	return clean + "-" + hex.EncodeToString(h[:4])
}

func repoNS(r hosts.Repo) string { return safeName(r.Key) }
func localNS(path string) string { return "local-" + safeName(path) }

func (e *Engine) store(r hosts.Repo) (*gitstore.Store, error) {
	name := safeName(e.groupKey(r))
	e.mu.Lock()
	defer e.mu.Unlock()
	if s, ok := e.stores[name]; ok {
		return s, nil
	}
	s, err := gitstore.Open(filepath.Join(e.CacheDir, "stores", name+".git"))
	if err != nil {
		return nil, err
	}
	e.stores[name] = s
	return s, nil
}

// ---- fetching -------------------------------------------------------------

func (e *Engine) cred(ctx context.Context, r hosts.Repo) (*gitstore.Cred, error) {
	a, ok := e.account(r.AccountID)
	if !ok {
		return nil, fmt.Errorf("repo %s belongs to unknown account %s", r.Key, r.AccountID)
	}
	tok, err := e.Tokens.Token(ctx, a)
	if err != nil {
		return nil, err
	}
	return &gitstore.Cred{User: hosts.GitUser(a), Token: tok}, nil
}

func (e *Engine) acquire(ctx context.Context) (func(), error) {
	select {
	case e.sem <- struct{}{}:
		return func() { <-e.sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *Engine) fetchRemote(ctx context.Context, s *gitstore.Store, r hosts.Repo) error {
	release, err := e.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	c, err := e.cred(ctx, r)
	if err != nil {
		return err
	}
	return s.FetchAll(ctx, r.CloneURL, repoNS(r), c)
}

// FetchError reports which part of a Fetch failed. Only Main means the repo's
// own branches are unavailable; Side covers the mirror and the local clone.
type FetchError struct {
	Main error
	Side error
}

func (f *FetchError) Error() string { return errors.Join(f.Main, f.Side).Error() }

// Fetch updates r, its mirror and its local clone in the group store.
// Errors for the mirror or the clone are reported but don't hide r's branches.
func (e *Engine) Fetch(ctx context.Context, r hosts.Repo) error {
	s, err := e.store(r)
	if err != nil {
		return &FetchError{Main: err}
	}
	var wg sync.WaitGroup
	var mainErr, mirErr, locErr error
	wg.Add(1)
	go func() { defer wg.Done(); mainErr = e.fetchRemote(ctx, s, r) }()
	if m, ok := e.Mirror(r); ok {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := e.fetchRemote(ctx, s, m); err != nil {
				mirErr = fmt.Errorf("mirror %s: %w", m.Key, err)
			}
		}()
	}
	if cl := e.Clones(r); len(cl) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.FetchAll(ctx, cl[0].Path, localNS(cl[0].Path), nil); err != nil {
				locErr = fmt.Errorf("local clone %s: %w", cl[0].Path, err)
			}
		}()
	}
	wg.Wait()
	if mainErr == nil {
		e.mu.Lock()
		e.fresh[r.Key] = true
		e.mu.Unlock()
	}
	if mainErr == nil && mirErr == nil && locErr == nil {
		return nil
	}
	return &FetchError{Main: mainErr, Side: errors.Join(mirErr, locErr)}
}

// Fresh reports whether r was fetched during this session.
func (e *Engine) Fresh(r hosts.Repo) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.fresh[r.Key]
}

// ---- sync status ----------------------------------------------------------

// Badge is one sync-status column. Has is false when there is no mirror/clone.
type Badge struct {
	Has bool
	Rel gitstore.Relation
}

// BranchStatus is one branch row.
type BranchStatus struct {
	gitstore.BranchRef
	Default bool
	Mirror  Badge
	Local   Badge
}

// Branches returns r's cached branches with badges (no network).
func (e *Engine) Branches(ctx context.Context, r hosts.Repo) ([]BranchStatus, error) {
	s, err := e.store(r)
	if err != nil {
		return nil, err
	}
	refs, err := s.Branches(ctx, repoNS(r))
	if err != nil {
		return nil, err
	}
	m, hasMirror := e.Mirror(r)
	cl := e.Clones(r)
	out := make([]BranchStatus, 0, len(refs))
	for _, b := range refs {
		st := BranchStatus{BranchRef: b, Default: b.Name == r.DefaultBranch}
		if hasMirror {
			rel, err := s.Relate(ctx, repoNS(r), repoNS(m), b.Name)
			if err != nil {
				return nil, err
			}
			st.Mirror = Badge{Has: true, Rel: rel}
		}
		if len(cl) > 0 {
			// self = local clone, other = this remote: Ahead means "local has more".
			rel, err := s.Relate(ctx, localNS(cl[0].Path), repoNS(r), b.Name)
			if err != nil {
				return nil, err
			}
			st.Local = Badge{Has: true, Rel: rel}
		}
		out = append(out, st)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Default != out[j].Default {
			return out[i].Default
		}
		return out[i].Time.After(out[j].Time)
	})
	return out, nil
}

// ---- actions --------------------------------------------------------------

// ActionKind distinguishes remote→remote moves from local-clone pushes.
type ActionKind int

const (
	RemoteFF     ActionKind = iota // fast-forward (or create) a remote branch via the cache store
	LocalPush                      // git push from the local clone with the user's own setup
	LocalPull                      // fast-forward the local clone's branch from the remote
	DeleteRemote                   // delete a remote branch
)

// Action is a planned, confirmable change to one branch.
type Action struct {
	Kind   ActionKind
	From   string // "<repo key>@<branch>" or "local <path>@<branch>"
	To     string
	SrcSHA string
	DstSHA string // "" = branch will be created
	Count  int    // commits the target gains (0 when creating)
	Note   string // extra warning shown in the confirm dialog

	store     *gitstore.Store
	dst       hosts.Repo
	dstBranch string
	clone     localscan.Clone
	touch     []hosts.Repo
}

// Summary is the one-line confirm text.
func (a *Action) Summary() string {
	switch {
	case a.Kind == DeleteRemote:
		return fmt.Sprintf("Delete %s (was %s)", a.To, short(a.DstSHA))
	case a.Kind == LocalPull && a.DstSHA == "":
		return fmt.Sprintf("Create local branch %s at %s", a.To, short(a.SrcSHA))
	case a.Kind == LocalPull:
		return fmt.Sprintf("Update %s %s → %s by %d commit(s) from %s", a.To, short(a.DstSHA), short(a.SrcSHA), a.Count, a.From)
	case a.DstSHA == "":
		return fmt.Sprintf("Create %s at %s (from %s)", a.To, short(a.SrcSHA), a.From)
	}
	return fmt.Sprintf("Fast-forward %s %s → %s by %d commit(s) from %s",
		a.To, short(a.DstSHA), short(a.SrcSHA), a.Count, a.From)
}

func short(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// RefusedError explains why nothing can be pushed or merged.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

func refused(f string, a ...any) error { return &RefusedError{Reason: fmt.Sprintf(f, a...)} }

// PlanPush fetches r (with mirror and clone) and returns every fast-forward
// that would bring a stale copy of branch up to date. More than one result
// means the user must choose.
func (e *Engine) PlanPush(ctx context.Context, r hosts.Repo, branch string) ([]*Action, error) {
	var fe *FetchError
	if err := e.Fetch(ctx, r); errors.As(err, &fe) && fe.Main != nil {
		return nil, fe.Main
	}
	s, err := e.store(r)
	if err != nil {
		return nil, err
	}
	self, ok, err := s.SHA(ctx, repoNS(r), branch)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, refused("%s@%s no longer exists", r.Key, branch)
	}
	var acts []*Action
	var why []string

	if m, ok := e.Mirror(r); ok {
		rel, err := s.Relate(ctx, repoNS(r), repoNS(m), branch)
		if err != nil {
			return nil, err
		}
		other, _, _ := s.SHA(ctx, repoNS(m), branch)
		switch rel.Kind {
		case gitstore.Ahead, gitstore.OtherMissing:
			acts = append(acts, &Action{Kind: RemoteFF, From: r.Key + "@" + branch, To: m.Key + "@" + branch,
				SrcSHA: self, DstSHA: other, Count: rel.Ahead, store: s, dst: m, dstBranch: branch, touch: []hosts.Repo{r, m}})
		case gitstore.Behind:
			acts = append(acts, &Action{Kind: RemoteFF, From: m.Key + "@" + branch, To: r.Key + "@" + branch,
				SrcSHA: other, DstSHA: self, Count: rel.Behind, store: s, dst: r, dstBranch: branch, touch: []hosts.Repo{r, m}})
		case gitstore.Diverged:
			why = append(why, fmt.Sprintf("%s has diverged from the mirror %s (%d vs %d commits)", branch, m.Key, rel.Ahead, rel.Behind))
		}
	}
	if cl := e.Clones(r); len(cl) > 0 {
		c := cl[0]
		rel, err := s.Relate(ctx, localNS(c.Path), repoNS(r), branch)
		if err != nil {
			return nil, err
		}
		switch rel.Kind {
		case gitstore.Ahead:
			lsha, _, _ := s.SHA(ctx, localNS(c.Path), branch)
			acts = append(acts, &Action{Kind: LocalPush, From: "local " + c.Path + "@" + branch, To: r.Key + "@" + branch,
				SrcSHA: lsha, DstSHA: self, Count: rel.Ahead, dst: r, dstBranch: branch, clone: c, touch: []hosts.Repo{r}})
		case gitstore.Diverged:
			why = append(why, fmt.Sprintf("your local %s has diverged from %s (%d vs %d commits)", branch, r.Key, rel.Ahead, rel.Behind))
		}
	}
	if len(acts) == 0 {
		if len(why) > 0 {
			return nil, refused("%s — resolve it in a terminal; gam never force-pushes", strings.Join(why, "; "))
		}
		return nil, refused("%s@%s is already in sync — nothing to push", r.Key, branch)
	}
	return acts, nil
}

// PlanMerge plans fast-forwarding dst@dstBranch to src@srcBranch. Both sides
// are fetched fresh into dst's store first, so the SHAs shown are current.
func (e *Engine) PlanMerge(ctx context.Context, src hosts.Repo, srcBranch string, dst hosts.Repo, dstBranch string) (*Action, error) {
	if src.Key == dst.Key && srcBranch == dstBranch {
		return nil, refused("source and target are the same branch")
	}
	s, err := e.store(dst)
	if err != nil {
		return nil, err
	}
	for _, side := range []struct {
		r hosts.Repo
		b string
	}{{src, srcBranch}, {dst, dstBranch}} {
		c, err := e.cred(ctx, side.r)
		if err != nil {
			return nil, err
		}
		release, err := e.acquire(ctx)
		if err != nil {
			return nil, err
		}
		err = s.FetchBranch(ctx, side.r.CloneURL, repoNS(side.r), side.b, c)
		release()
		if err != nil {
			return nil, fmt.Errorf("fetch %s@%s: %w", side.r.Key, side.b, err)
		}
	}
	srcSHA, _, err := s.SHA(ctx, repoNS(src), srcBranch)
	if err != nil {
		return nil, err
	}
	dstSHA, _, err := s.SHA(ctx, repoNS(dst), dstBranch)
	if err != nil {
		return nil, err
	}
	from, to := src.Key+"@"+srcBranch, dst.Key+"@"+dstBranch
	rel, err := s.RelateSHAs(ctx, srcSHA, dstSHA)
	if err != nil {
		return nil, err
	}
	switch rel.Kind {
	case gitstore.Same:
		return nil, refused("%s already points at %s — nothing to merge", to, short(srcSHA))
	case gitstore.Behind:
		return nil, refused("%s already contains everything in %s — nothing to merge", to, from)
	case gitstore.Diverged:
		return nil, refused("%s has %d commit(s) that %s lacks — not a fast-forward; resolve in a terminal", to, rel.Behind, from)
	}
	return &Action{Kind: RemoteFF, From: from, To: to, SrcSHA: srcSHA, DstSHA: dstSHA, Count: rel.Ahead,
		store: s, dst: dst, dstBranch: dstBranch, touch: []hosts.Repo{dst}}, nil
}

// Execute performs a planned action and re-fetches what it touched.
func (e *Engine) Execute(ctx context.Context, a *Action) error {
	if err := e.run(ctx, a); err != nil {
		return err
	}
	return e.refetch(ctx, a.touch)
}

func (e *Engine) run(ctx context.Context, a *Action) error {
	switch a.Kind {
	case RemoteFF:
		c, err := e.cred(ctx, a.dst)
		if err != nil {
			return err
		}
		return a.store.FastForward(ctx, a.SrcSHA, repoNS(a.dst), a.dst.CloneURL, a.dstBranch, c)
	case LocalPush:
		return gitstore.PushLocal(ctx, a.clone.Path, a.clone.Remote, a.dstBranch)
	case LocalPull:
		return gitstore.PullFF(ctx, a.clone.Path, a.clone.Remote, a.dstBranch)
	case DeleteRemote:
		c, err := e.cred(ctx, a.dst)
		if err != nil {
			return err
		}
		return a.store.DeleteRemoteBranch(ctx, repoNS(a.dst), a.dst.CloneURL, a.dstBranch, c)
	}
	return fmt.Errorf("unknown action kind %d", a.Kind)
}

func (e *Engine) refetch(ctx context.Context, repos []hosts.Repo) error {
	seen := map[string]bool{}
	var errs []error
	for _, r := range repos {
		if seen[r.Key] {
			continue
		}
		seen[r.Key] = true
		if err := e.Fetch(ctx, r); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("done, but refreshing failed: %w", errors.Join(errs...))
	}
	return nil
}

// Touched lists repos whose rows should be reloaded after the action.
func (a *Action) Touched() []hosts.Repo { return a.touch }
