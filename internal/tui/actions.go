package tui

import (
	"context"
	"fmt"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"gam/internal/core"
	"gam/internal/gitstore"
	"gam/internal/hosts"
	"gam/internal/sysopen"
)

// actionOp wraps a single planned action for the confirm dialog.
func (m Model) actionOp(a *core.Action) *op {
	o := &op{title: a.Summary(), touch: a.Touched()}
	switch a.Kind {
	case core.DeleteRemote:
		o.title = "Delete branch " + a.To
		o.danger = true
		o.lines = []string{"  was at  " + short(a.DstSHA)}
	case core.LocalPull:
		o.lines = []string{"  from  " + a.From + "  " + short(a.SrcSHA), "  to    " + a.To + "  " + orNew(short(a.DstSHA)) + " → " + short(a.SrcSHA)}
	default:
		o.lines = []string{"  from  " + a.From + "  " + short(a.SrcSHA), "  to    " + a.To + "  " + orNew(short(a.DstSHA)) + " → " + short(a.SrcSHA)}
	}
	if a.Kind == core.LocalPush {
		o.lines = append(o.lines, "", "Pushed from your local clone with your own git/SSH setup.")
	}
	if a.Note != "" {
		o.lines = append(o.lines, "", a.Note)
	}
	if a.Kind == core.DeleteRemote {
		o.lines = append(o.lines, "", "This cannot be undone from gam.")
	}
	o.run = func(ctx context.Context) (string, error) {
		return a.Summary(), m.e.Execute(ctx, a)
	}
	return o
}

func short(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// repoAtCursor returns the repo of the selected repo or branch row.
func (m Model) repoAtCursor() (hosts.Repo, bool) {
	cur, ok := m.current()
	if !ok || cur.kind == acctRow {
		return hosts.Repo{}, false
	}
	return m.e.Repo(cur.repoKey)
}

func (m Model) plan(status string, f func() ([]*op, error)) (tea.Model, tea.Cmd) {
	m.busy++
	m.setStatus(status, false)
	return m, func() tea.Msg {
		ops, err := f()
		return planMsg{ops: ops, err: err}
	}
}

// s — bring every branch of the repo and its mirror level.
func (m Model) sync() (tea.Model, tea.Cmd) {
	r, ok := m.repoAtCursor()
	if !ok {
		m.setStatus("select a repo to sync with its mirror", true)
		return m, nil
	}
	return m.plan("comparing "+r.Key+" with its mirror…", func() ([]*op, error) {
		b, err := m.e.PlanSync(m.ctx, r)
		if err != nil {
			return nil, err
		}
		o := &op{title: fmt.Sprintf("%s — %d branch(es)", b.Title, len(b.Actions)), touch: b.Touched()}
		for _, a := range b.Actions {
			o.lines = append(o.lines, "  "+a.Summary())
		}
		for _, sk := range b.Skipped {
			o.lines = append(o.lines, "  skipped: "+sk)
		}
		o.run = func(ctx context.Context) (string, error) {
			res, err := m.e.ExecuteBatch(ctx, b)
			return fmt.Sprintf("synced %d branch(es) of %s", res.Done, r.Key), err
		}
		return []*op{o}, nil
	})
}

// M — create the repo on another account and push everything.
func (m Model) createMirror() (tea.Model, tea.Cmd) {
	r, ok := m.repoAtCursor()
	if !ok {
		m.setStatus("select a repo to mirror", true)
		return m, nil
	}
	targets := m.e.MirrorTargets(r)
	if len(targets) == 0 {
		m.setStatus("every other account already has a repo paired with "+r.Key, true)
		return m, nil
	}
	vis := "public"
	if r.Private {
		vis = "private"
	}
	var ops []*op
	for _, a := range targets {
		acct := a
		o := &op{
			title: fmt.Sprintf("Create %s repo %q on %s", vis, r.Name, acct.ID),
			lines: []string{"  then push every branch of " + r.Key + " to it", "  the two repos become mirrors (⇄)"},
		}
		o.run = func(ctx context.Context) (string, error) {
			nr, res, err := m.e.CreateMirror(ctx, r, acct.ID)
			if nr.Key == "" {
				return "", err
			}
			return fmt.Sprintf("created %s and pushed %d branch(es)", nr.Key, res.Done), err
		}
		o.touch = []hosts.Repo{r}
		ops = append(ops, o)
	}
	m.setStatus("", false)
	if len(ops) == 1 {
		m.confirm, m.modal = ops[0], confirmModal
	} else {
		m.choices, m.modal = ops, chooseModal
	}
	return m, nil
}

// c — clone the repo into the clone directory.
func (m Model) clone() (tea.Model, tea.Cmd) {
	r, ok := m.repoAtCursor()
	if !ok {
		m.setStatus("select a repo to clone", true)
		return m, nil
	}
	if cl := m.e.Clones(r); len(cl) > 0 {
		m.setStatus("already cloned at "+tildify(cl[0].Path), false)
		return m, nil
	}
	o := &op{
		title: "Clone " + r.Key,
		lines: []string{"  into  " + tildify(m.e.CloneDest(r)), "  over HTTPS, authenticated through gam (no SSH key needed)"},
		touch: []hosts.Repo{r},
	}
	o.run = func(ctx context.Context) (string, error) {
		dest, err := m.e.Clone(ctx, r)
		return "cloned to " + tildify(dest), err
	}
	m.confirm, m.modal = o, confirmModal
	return m, nil
}

// u — fast-forward the local clone's branch.
func (m Model) pull() (tea.Model, tea.Cmd) {
	r, b, ok := m.branchAtCursor()
	if !ok {
		m.setStatus("select a branch to update in your local clone", true)
		return m, nil
	}
	return m.plan("checking your local "+b+"…", func() ([]*op, error) {
		a, err := m.e.PlanPull(m.ctx, r, b)
		if err != nil {
			return nil, err
		}
		return []*op{m.actionOp(a)}, nil
	})
}

// D — delete a remote branch.
func (m Model) deleteBranch() (tea.Model, tea.Cmd) {
	r, b, ok := m.branchAtCursor()
	if !ok {
		m.setStatus("select a branch to delete", true)
		return m, nil
	}
	return m.plan("checking "+r.Key+"@"+b+"…", func() ([]*op, error) {
		a, err := m.e.PlanDelete(m.ctx, r, b)
		if err != nil {
			return nil, err
		}
		return []*op{m.actionOp(a)}, nil
	})
}

// b — create a branch from the selected one.
func (m Model) newBranch() (tea.Model, tea.Cmd) {
	r, b, ok := m.branchAtCursor()
	if !ok {
		m.setStatus("select the branch to start the new one from", true)
		return m, nil
	}
	m.inputFor = &mark{repo: r, branch: b}
	m.inputKind = "branch"
	m.input.Prompt = "new branch: "
	m.input.SetValue("")
	m.input.Placeholder = "name (from " + b + ")"
	m.input.Focus()
	m.modal = inputModal
	return m, textinput.Blink
}

// o — open the repo or branch page.
func (m Model) openWeb() (tea.Model, tea.Cmd) {
	r, ok := m.repoAtCursor()
	if !ok {
		m.setStatus("select a repo or branch to open", true)
		return m, nil
	}
	_, b, _ := m.branchAtCursor()
	a, _ := m.e.AccountOf(r)
	u := r.BranchURL(a.Kind, b)
	if err := sysopen.OpenURL(u); err != nil {
		m.setStatus(err.Error(), true)
	} else {
		m.setStatus("opened "+u, false)
	}
	return m, nil
}

// y — copy the clone URL (SSH when known, else HTTPS).
func (m Model) copyURL() (tea.Model, tea.Cmd) {
	r, ok := m.repoAtCursor()
	if !ok {
		m.setStatus("select a repo to copy its URL", true)
		return m, nil
	}
	u := r.SSHURL
	if u == "" {
		u = r.CloneURL
	}
	if err := sysopen.Copy(u); err != nil {
		m.setStatus(err.Error(), true)
	} else {
		m.setStatus("copied "+u, false)
	}
	return m, nil
}

// F — fetch every visible repo (respecting the engine's concurrency limit).
func (m Model) fetchAll() (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	n := 0
	for _, a := range m.e.Accounts() {
		for _, r := range m.e.Repos(a.ID) {
			if !m.visible(r) {
				continue
			}
			rs := m.repo(r.Key)
			if rs.loading {
				continue
			}
			rs.loading = true
			cmds = append(cmds, m.fetch(r))
			n++
		}
	}
	m.setStatus(fmt.Sprintf("fetching %d repos…", n), false)
	return m, tea.Batch(cmds...)
}

// d — commits that differ from the mirror and the local clone.
func (m Model) showDetails() (tea.Model, tea.Cmd) {
	r, b, ok := m.branchAtCursor()
	if !ok {
		m.setStatus("select a branch to see its details", true)
		return m, nil
	}
	m.busy++
	return m, func() tea.Msg {
		d, err := m.e.BranchDetails(m.ctx, r, b)
		if err != nil {
			return detailsMsg{err: err}
		}
		return detailsMsg{lines: detailLines(d)}
	}
}

func detailLines(d *core.Details) []string {
	out := []string{
		stTitle.Render(d.Repo.Key + "@" + d.Branch.Name),
		stDim.Render(fmt.Sprintf("%s · last commit %s ago", d.Branch.SHA, age(d.Branch.Time))),
		"",
	}
	section := func(title string, cs []gitstore.Commit, empty string) {
		out = append(out, stRepo.Render(title))
		if len(cs) == 0 {
			out = append(out, stDim.Render("  "+empty))
		}
		for _, c := range cs {
			out = append(out, fmt.Sprintf("  %s %s %s", stOK.Render(short(c.SHA)), c.Subject,
				stDim.Render("— "+c.Author+", "+age(c.Time))))
		}
		out = append(out, "")
	}
	if d.MirrorKey != "" {
		section("Only here (not on "+d.MirrorKey+")", d.OnlyHere, "nothing")
		section("Only on "+d.MirrorKey, d.OnlyMirror, "nothing")
	} else {
		out = append(out, stDim.Render("No mirror — press M to create one."), "")
	}
	if d.LocalPath != "" {
		where := tildify(d.LocalPath)
		if d.CheckedOut {
			where += " (checked out)"
		}
		section("Only in your local clone "+where, d.OnlyLocal, "nothing")
		section("Not yet in your local clone", d.OnlyRemote, "nothing")
	} else {
		out = append(out, stDim.Render("No local clone — press c to clone it."), "")
	}
	section("Recent history", d.Recent, "no commits")
	out = append(out, stDim.Render("↑/↓ scroll · any other key closes"))
	return out
}

// summaryOf derives a repo's attention count from its loaded branches.
func summaryOf(rs *repoState) (out, diverged int) {
	if rs == nil {
		return 0, 0
	}
	for _, b := range rs.branches {
		if core.NeedsAttention(b) {
			out++
		}
		if b.Mirror.Rel.Kind == gitstore.Diverged || b.Local.Rel.Kind == gitstore.Diverged {
			diverged++
		}
	}
	return out, diverged
}

func needsAttention(rs *repoState) bool {
	if rs == nil {
		return false
	}
	n, _ := summaryOf(rs)
	return n > 0 || rs.err != nil
}
