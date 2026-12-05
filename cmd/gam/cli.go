package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"

	"gam/internal/auth"
	"gam/internal/config"
	"gam/internal/core"
	"gam/internal/hosts"
	"gam/internal/sysopen"
)

// newEngine builds the production engine.
func newEngine(cfg *config.Config, path string) *core.Engine {
	e := core.New(cfg, config.DefaultCacheDir(), &auth.Source{Store: auth.Keyring{}, Cfg: cfg})
	e.Save = func() error { return cfg.Save(path) }
	return e
}

// session is an engine ready for one CLI command.
type session struct {
	e   *core.Engine
	ctx context.Context
	yes bool
}

// splitArgs separates flags (anything starting with -) from positionals.
func splitArgs(args []string) (pos []string, flags map[string]bool) {
	flags = map[string]bool{}
	for _, a := range args {
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags[strings.TrimLeft(a, "-")] = true
		} else {
			pos = append(pos, a)
		}
	}
	return pos, flags
}

// open loads config, cached repos (refreshing accounts with no cache) and
// local clones.
func open(flags map[string]bool, refresh bool) (*session, func(), error) {
	cfg, path, err := loadConfig()
	if err != nil {
		return nil, nil, err
	}
	if len(cfg.Accounts) == 0 {
		return nil, nil, errors.New("no accounts — run `gam login github` (or gitlab/gitea) first")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	e := newEngine(cfg, path)
	e.LoadCache()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []string
	for _, a := range cfg.Accounts {
		if !refresh && len(e.Repos(a.ID)) > 0 {
			continue
		}
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if err := e.RefreshRepos(ctx, id); err != nil {
				mu.Lock()
				errs = append(errs, id+": "+err.Error())
				mu.Unlock()
			}
		}(a.ID)
	}
	wg.Wait()
	for _, msg := range errs {
		fmt.Fprintln(os.Stderr, "warning:", msg)
	}
	if err := e.ScanLocal(); err != nil {
		fmt.Fprintln(os.Stderr, "warning: scanning clones:", err)
	}
	return &session{e: e, ctx: ctx, yes: flags["y"] || flags["yes"]}, stop, nil
}

func (s *session) confirm(lines ...string) bool {
	for _, l := range lines {
		fmt.Println(l)
	}
	if s.yes {
		return true
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Println("not a terminal and no --yes given; nothing done")
		return false
	}
	fmt.Print("Proceed? [y/N] ")
	ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	ans = strings.ToLower(strings.TrimSpace(ans))
	return ans == "y" || ans == "yes"
}

func describe(a *core.Action) []string {
	out := []string{a.Summary()}
	if a.Note != "" {
		out = append(out, "  "+a.Note)
	}
	return out
}

func need(pos []string, n int, usage string) error {
	if len(pos) != n {
		return errors.New("usage: gam " + usage)
	}
	return nil
}

// ---- status -----------------------------------------------------------------

type jsonBranch struct {
	Name    string `json:"name"`
	SHA     string `json:"sha"`
	Default bool   `json:"default"`
	Mirror  string `json:"mirror"`
	Ahead   int    `json:"mirror_ahead"`
	Behind  int    `json:"mirror_behind"`
	Local   string `json:"local"`
	LAhead  int    `json:"local_ahead"`
	LBehind int    `json:"local_behind"`
}

type jsonRepo struct {
	Key      string       `json:"key"`
	Account  string       `json:"account"`
	Private  bool         `json:"private"`
	Mirror   string       `json:"mirror,omitempty"`
	Local    string       `json:"local,omitempty"`
	Error    string       `json:"error,omitempty"`
	Branches []jsonBranch `json:"branches"`
}

func cmdStatus(args []string) error {
	pos, flags := splitArgs(args)
	s, stop, err := open(flags, flags["fetch"])
	if err != nil {
		return err
	}
	defer stop()
	filter := strings.ToLower(strings.Join(pos, " "))
	var repos []hosts.Repo
	for _, r := range s.e.AllRepos() {
		if (r.Archived || r.Fork) && !flags["all"] {
			continue
		}
		if filter == "" || strings.Contains(strings.ToLower(r.Key), filter) {
			repos = append(repos, r)
		}
	}
	fetchErr := map[string]error{}
	if flags["fetch"] {
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, r := range repos {
			wg.Add(1)
			go func(r hosts.Repo) {
				defer wg.Done()
				if err := s.e.Fetch(s.ctx, r); err != nil {
					mu.Lock()
					fetchErr[r.Key] = err
					mu.Unlock()
				}
			}(r)
		}
		wg.Wait()
	}
	var out []jsonRepo
	for _, r := range repos {
		jr := jsonRepo{Key: r.Key, Account: r.AccountID, Private: r.Private}
		if m, ok := s.e.Mirror(r); ok {
			jr.Mirror = m.Key
		}
		if cl := s.e.Clones(r); len(cl) > 0 {
			jr.Local = cl[0].Path
		}
		if err := fetchErr[r.Key]; err != nil {
			jr.Error = err.Error()
		}
		bs, _ := s.e.Branches(s.ctx, r)
		for _, b := range bs {
			if flags["dirty"] && !core.NeedsAttention(b) {
				continue
			}
			jr.Branches = append(jr.Branches, jsonBranch{Name: b.Name, SHA: b.SHA, Default: b.Default,
				Mirror: b.Mirror.Word(), Ahead: b.Mirror.Rel.Ahead, Behind: b.Mirror.Rel.Behind,
				Local: b.Local.Word(), LAhead: b.Local.Rel.Ahead, LBehind: b.Local.Rel.Behind})
		}
		if flags["dirty"] && len(jr.Branches) == 0 && jr.Error == "" {
			continue
		}
		out = append(out, jr)
	}
	if flags["json"] {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	if !flags["fetch"] {
		fmt.Fprintln(os.Stderr, "(cached status — add --fetch for live data)")
	}
	acct := ""
	for _, jr := range out {
		if jr.Account != acct {
			acct = jr.Account
			fmt.Println(acct)
		}
		r, _ := s.e.Repo(jr.Key)
		line := "  " + r.Path
		if jr.Mirror != "" {
			line += "  ⇄ " + jr.Mirror
		}
		if jr.Local != "" {
			line += "  L " + tilde(jr.Local)
		}
		if jr.Error != "" {
			line += "  ✗ " + firstLine(jr.Error)
		}
		fmt.Println(line)
		bs, _ := s.e.Branches(s.ctx, r)
		for _, b := range bs {
			if flags["dirty"] && !core.NeedsAttention(b) {
				continue
			}
			fmt.Printf("    %-30s %.7s  ⇄ %-6s L %s\n", b.Name, b.SHA, b.Mirror.Text(), b.Local.Text())
		}
	}
	return nil
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

// ---- actions ------------------------------------------------------------------

func cmdPush(args []string) error {
	pos, flags := splitArgs(args)
	if err := need(pos, 1, "push REPO@BRANCH [-y]"); err != nil {
		return err
	}
	s, stop, err := open(flags, false)
	if err != nil {
		return err
	}
	defer stop()
	r, b, err := s.findBranch(pos[0])
	if err != nil {
		return err
	}
	acts, err := s.e.PlanPush(s.ctx, r, b)
	if err != nil {
		return err
	}
	for _, a := range acts {
		if !s.confirm(describe(a)...) {
			continue
		}
		if err := s.e.Execute(s.ctx, a); err != nil {
			return err
		}
		fmt.Println("✓ done")
	}
	return nil
}

func cmdPull(args []string) error {
	pos, flags := splitArgs(args)
	if err := need(pos, 1, "pull REPO@BRANCH [-y]"); err != nil {
		return err
	}
	s, stop, err := open(flags, false)
	if err != nil {
		return err
	}
	defer stop()
	r, b, err := s.findBranch(pos[0])
	if err != nil {
		return err
	}
	a, err := s.e.PlanPull(s.ctx, r, b)
	if err != nil {
		return err
	}
	if !s.confirm(describe(a)...) {
		return nil
	}
	if err := s.e.Execute(s.ctx, a); err != nil {
		return err
	}
	fmt.Println("✓ done")
	return nil
}

func cmdMerge(args []string) error {
	pos, flags := splitArgs(args)
	if err := need(pos, 2, "merge SRC@BRANCH DST@BRANCH [-y]"); err != nil {
		return err
	}
	s, stop, err := open(flags, false)
	if err != nil {
		return err
	}
	defer stop()
	src, sb, err := s.findBranch(pos[0])
	if err != nil {
		return err
	}
	dst, db, err := s.findBranch(pos[1])
	if err != nil {
		return err
	}
	a, err := s.e.PlanMerge(s.ctx, src, sb, dst, db)
	if err != nil {
		return err
	}
	if !s.confirm(describe(a)...) {
		return nil
	}
	if err := s.e.Execute(s.ctx, a); err != nil {
		return err
	}
	fmt.Println("✓ done")
	return nil
}

func cmdSync(args []string) error {
	pos, flags := splitArgs(args)
	if !flags["all"] {
		if err := need(pos, 1, "sync REPO [-y]  |  gam sync --all [-y]"); err != nil {
			return err
		}
	}
	s, stop, err := open(flags, flags["all"])
	if err != nil {
		return err
	}
	defer stop()
	var repos []hosts.Repo
	if flags["all"] {
		seen := map[string]bool{}
		for _, r := range s.e.AllRepos() {
			m, ok := s.e.Mirror(r)
			if !ok || seen[r.Key] || r.Archived {
				continue
			}
			seen[r.Key], seen[m.Key] = true, true
			repos = append(repos, r)
		}
	} else {
		r, err := s.findRepo(pos[0])
		if err != nil {
			return err
		}
		repos = []hosts.Repo{r}
	}
	failed := 0
	for _, r := range repos {
		b, err := s.e.PlanSync(s.ctx, r)
		var re *core.RefusedError
		if errors.As(err, &re) {
			fmt.Println("·", re.Reason)
			continue
		}
		if err != nil {
			fmt.Println("✗", r.Key+":", err)
			failed++
			continue
		}
		lines := []string{b.Title + ":"}
		for _, a := range b.Actions {
			lines = append(lines, "  "+a.Summary())
		}
		for _, sk := range b.Skipped {
			lines = append(lines, "  skipped: "+sk)
		}
		if !s.confirm(lines...) {
			continue
		}
		res, err := s.e.ExecuteBatch(s.ctx, b)
		if err != nil {
			fmt.Println("✗", err)
			failed++
			continue
		}
		fmt.Printf("✓ %d branch(es) updated\n", res.Done)
	}
	if failed > 0 {
		return fmt.Errorf("%d repo(s) failed", failed)
	}
	return nil
}

func cmdMirror(args []string) error {
	pos, flags := splitArgs(args)
	if err := need(pos, 2, "mirror REPO ACCOUNT-ID [-y]   (see `gam accounts`)"); err != nil {
		return err
	}
	s, stop, err := open(flags, false)
	if err != nil {
		return err
	}
	defer stop()
	r, err := s.findRepo(pos[0])
	if err != nil {
		return err
	}
	vis := "public"
	if r.Private {
		vis = "private"
	}
	if !s.confirm(fmt.Sprintf("Create %s repo %q on %s and push every branch of %s", vis, r.Name, pos[1], r.Key)) {
		return nil
	}
	nr, res, err := s.e.CreateMirror(s.ctx, r, pos[1])
	if nr.Key != "" {
		fmt.Println("✓ created", nr.Key)
	}
	if err != nil {
		return err
	}
	fmt.Printf("✓ pushed %d branch(es)\n", res.Done)
	return nil
}

func cmdClone(args []string) error {
	pos, flags := splitArgs(args)
	if err := need(pos, 1, "clone REPO"); err != nil {
		return err
	}
	s, stop, err := open(flags, false)
	if err != nil {
		return err
	}
	defer stop()
	r, err := s.findRepo(pos[0])
	if err != nil {
		return err
	}
	fmt.Println("cloning", r.Key, "→", s.e.CloneDest(r))
	dest, err := s.e.Clone(s.ctx, r)
	if err != nil {
		return err
	}
	fmt.Println("✓ cloned to", dest, "(HTTPS, authenticated through `gam credential`)")
	return nil
}

func cmdBranch(args []string) error {
	pos, flags := splitArgs(args)
	if err := need(pos, 2, "branch REPO@FROM NEW-NAME"); err != nil {
		return err
	}
	s, stop, err := open(flags, false)
	if err != nil {
		return err
	}
	defer stop()
	r, from, err := s.findBranch(pos[0])
	if err != nil {
		return err
	}
	if err := s.e.CreateBranch(s.ctx, r, from, pos[1]); err != nil {
		return err
	}
	fmt.Printf("✓ created %s@%s from %s\n", r.Key, pos[1], from)
	return nil
}

func cmdDeleteBranch(args []string) error {
	pos, flags := splitArgs(args)
	if err := need(pos, 1, "delete-branch REPO@BRANCH [-y]"); err != nil {
		return err
	}
	s, stop, err := open(flags, false)
	if err != nil {
		return err
	}
	defer stop()
	r, b, err := s.findBranch(pos[0])
	if err != nil {
		return err
	}
	if !strings.Contains(pos[0], "@") {
		return errors.New("name the branch explicitly: REPO@BRANCH")
	}
	a, err := s.e.PlanDelete(s.ctx, r, b)
	if err != nil {
		return err
	}
	if !s.confirm(describe(a)...) {
		return nil
	}
	if err := s.e.Execute(s.ctx, a); err != nil {
		return err
	}
	fmt.Println("✓ deleted")
	return nil
}

func cmdOpen(args []string) error {
	pos, flags := splitArgs(args)
	if err := need(pos, 1, "open REPO[@BRANCH]"); err != nil {
		return err
	}
	s, stop, err := open(flags, false)
	if err != nil {
		return err
	}
	defer stop()
	r, b, err := s.findBranch(pos[0])
	if err != nil {
		return err
	}
	if !strings.Contains(pos[0], "@") {
		b = ""
	}
	a, _ := s.e.AccountOf(r)
	u := r.BranchURL(a.Kind, b)
	fmt.Println(u)
	return sysopen.OpenURL(u)
}

// ---- git credential helper ----------------------------------------------------

func credential(args []string) error {
	if len(args) == 0 || args[0] != "get" {
		return nil // store/erase: gam's tokens live in the keyring, nothing to do
	}
	req := auth.ReadCredRequest(os.Stdin)
	cfg, _, err := loadConfig()
	if err != nil {
		return err
	}
	a, ok := auth.PickAccount(cfg.Accounts, req)
	if !ok {
		return nil // let git ask the next helper
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tok, err := (&auth.Source{Store: auth.Keyring{}, Cfg: cfg}).Token(ctx, a)
	if err != nil {
		return err
	}
	fmt.Printf("username=%s\npassword=%s\n", hosts.GitUser(a), tok)
	return nil
}

func setupGit(args []string) error {
	_, flags := splitArgs(args)
	cfg, _, err := loadConfig()
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	var cmds [][]string
	for _, a := range cfg.Accounts {
		h := a.Host()
		if seen[h] {
			continue
		}
		seen[h] = true
		u := "https://" + h
		cmds = append(cmds,
			[]string{"git", "config", "--global", "--replace-all", "credential." + u + ".helper", ""},
			[]string{"git", "config", "--global", "--add", "credential." + u + ".helper", "!gam credential"},
			[]string{"git", "config", "--global", "credential." + u + ".useHttpPath", "true"},
		)
	}
	if len(cmds) == 0 {
		return errors.New("no accounts yet")
	}
	if !flags["apply"] {
		fmt.Println("These commands make plain `git push`/`git pull` over HTTPS use gam's tokens")
		fmt.Println("for your accounts' hosts (run `gam setup-git --apply` to do it):")
		fmt.Println()
		for _, c := range cmds {
			fmt.Println("  " + shellJoin(c))
		}
		return nil
	}
	for _, c := range cmds {
		if out, err := runCmd(c...); err != nil {
			return fmt.Errorf("%s: %v %s", shellJoin(c), err, out)
		}
	}
	fmt.Println("✓ git now asks gam for HTTPS credentials on:", strings.Join(keys(seen), ", "))
	return nil
}

func tilde(p string) string {
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, h+"/") {
		return "~" + strings.TrimPrefix(p, h)
	}
	return p
}

func cmdVisibility(args []string) error {
	pos, flags := splitArgs(args)
	if len(pos) != 2 || (pos[1] != "private" && pos[1] != "public") {
		return errors.New("usage: gam visibility REPO private|public [-y]")
	}
	s, stop, err := open(flags, false)
	if err != nil {
		return err
	}
	defer stop()
	r, err := s.findRepo(pos[0])
	if err != nil {
		return err
	}
	private := pos[1] == "private"
	if r.Private == private {
		fmt.Println(r.Key, "is already", pos[1])
		return nil
	}
	lines := []string{"Make " + r.Key + " " + pos[1]}
	if !private {
		lines = append(lines, "  Anyone on the internet will be able to see the code and its history.")
	}
	if !s.confirm(lines...) {
		return nil
	}
	if err := s.e.SetPrivate(s.ctx, r, private); err != nil {
		return err
	}
	fmt.Println("✓", r.Key, "is now", pos[1])
	return nil
}

// findRepo resolves a repo, re-listing every account once if the cached list
// doesn't know it (e.g. right after a repo was created or renamed).
func (s *session) findRepo(spec string) (hosts.Repo, error) {
	r, err := s.e.FindRepo(spec)
	if err != nil && strings.Contains(err.Error(), "no repo matches") {
		s.refreshAll()
		return s.e.FindRepo(spec)
	}
	return r, err
}

func (s *session) findBranch(spec string) (hosts.Repo, string, error) {
	r, b, err := s.e.FindBranch(spec)
	if err != nil && strings.Contains(err.Error(), "no repo matches") {
		s.refreshAll()
		return s.e.FindBranch(spec)
	}
	return r, b, err
}

func (s *session) refreshAll() {
	for _, a := range s.e.Accounts() {
		if err := s.e.RefreshRepos(s.ctx, a.ID); err != nil {
			fmt.Fprintln(os.Stderr, "warning:", a.ID+":", err)
		}
	}
}
