package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"gam/internal/config"
	"gam/internal/hosts"
)

// setting is one line of the settings screen.
type setting struct {
	label  string
	value  string
	change func(m *Model) tea.Cmd // toggles/cycles the value, or opens a prompt
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func (m *Model) settings() []setting {
	c := m.e.Cfg
	vis := map[string]string{"": "same as the original", "private": "always private", "public": "always public"}[c.MirrorVisibility]
	items := []setting{
		{"Show archived repos and forks", onOff(c.ShowHidden), func(m *Model) tea.Cmd {
			c.ShowHidden = !c.ShowHidden
			m.showHidden = c.ShowHidden
			m.rebuild()
			return nil
		}},
		{"Fetch every repo when gam opens", onOff(c.FetchOnStart), func(m *Model) tea.Cmd {
			c.FetchOnStart = !c.FetchOnStart
			return nil
		}},
		{"Show the hotkey legend", onOff(!c.HideHints), func(m *Model) tea.Cmd {
			c.HideHints = !c.HideHints
			return nil
		}},
		{"New mirrors (M) are", vis, func(m *Model) tea.Cmd {
			next := map[string]string{"": "private", "private": "public", "public": ""}
			c.MirrorVisibility = next[c.MirrorVisibility]
			return nil
		}},
		{"Clone into", c.CloneRoot(), func(m *Model) tea.Cmd {
			return m.prompt("clonedir", "clone into: ", c.CloneRoot())
		}},
		{"Look for local clones in", strings.Join(c.ScanRoots, ", "), func(m *Model) tea.Cmd {
			return m.prompt("scanroots", "folders (comma-separated): ", strings.Join(c.ScanRoots, ", "))
		}},
	}
	for i := range c.Accounts {
		a := &c.Accounts[i]
		val := "only repos I own"
		if a.Include == config.IncludeAll {
			val = "also org, group & collaborator repos"
		}
		items = append(items, setting{a.ID + " lists", val, func(m *Model) tea.Cmd {
			if a.Include == config.IncludeAll {
				a.Include = ""
			} else {
				a.Include = config.IncludeAll
			}
			m.acct(a.ID).loading = true
			return m.refreshRepos(a.ID)
		}})
	}
	return items
}

func (m *Model) prompt(kind, label, value string) tea.Cmd {
	m.inputKind = kind
	m.input.Prompt = label
	m.input.Placeholder = ""
	m.input.SetValue(value)
	m.input.CursorEnd()
	m.input.Focus()
	m.modal = inputModal
	return textinput.Blink
}

func (m Model) settingsKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	items := m.settings()
	switch k.String() {
	case "up", "k":
		if m.setCur > 0 {
			m.setCur--
		}
	case "down", "j":
		if m.setCur < len(items)-1 {
			m.setCur++
		}
	case "enter", " ", "right", "l":
		cmd := items[m.setCur].change(&m)
		if m.modal == settingsModal { // not a prompt: save right away
			m.saveSettings()
		}
		return m, cmd
	case "esc", "q", "S":
		m.modal = noModal
	}
	return m, nil
}

func (m *Model) saveSettings() {
	if err := m.e.SaveConfig(); err != nil {
		m.setStatus("✗ saving settings: "+err.Error(), true)
		return
	}
	m.setStatus("✓ settings saved", false)
}

// saveSettingInput applies a text setting from the prompt.
func (m Model) saveSettingInput() (tea.Model, tea.Cmd) {
	val := strings.TrimSpace(m.input.Value())
	m.modal = settingsModal
	c := m.e.Cfg
	var cmd tea.Cmd
	switch m.inputKind {
	case "clonedir":
		c.CloneDir = val
	case "scanroots":
		var roots []string
		for _, r := range strings.Split(val, ",") {
			if r = strings.TrimSpace(r); r != "" {
				roots = append(roots, r)
			}
		}
		if len(roots) == 0 {
			m.setStatus("need at least one folder", true)
			return m, nil
		}
		c.ScanRoots = roots
		cmd = m.scan()
	}
	m.saveSettings()
	return m, cmd
}

func (m Model) settingsView() string {
	items := m.settings()
	lw := 0
	for _, it := range items {
		if w := ansi.StringWidth(it.label); w > lw {
			lw = w
		}
	}
	lines := []string{stTitle.Render("Settings"), stDim.Render("saved to " + configHint), ""}
	for i, it := range items {
		line := "  " + padRight(it.label, lw) + "   " + stRepo.Render(it.value)
		if i == m.setCur {
			line = stCursor.Render(padRight("› "+padRight(it.label, lw)+"   "+it.value, lw+40))
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

const configHint = "~/.config/gam/config.toml"

// v — flip a repo between private and public.
func (m Model) toggleVisibility() (tea.Model, tea.Cmd) {
	r, ok := m.repoAtCursor()
	if !ok {
		m.setStatus("select a repo to change its visibility", true)
		return m, nil
	}
	to, makePrivate := "private", !r.Private
	if r.Private {
		to = "public"
	}
	o := &op{title: fmt.Sprintf("Make %s %s", r.Key, to), touch: []hosts.Repo{r}}
	if makePrivate {
		o.lines = []string{"  Only you (and people you added) will be able to see it."}
	} else {
		o.danger = true
		o.lines = []string{"  Anyone on the internet will be able to see and download the code,", "  including its full history."}
	}
	o.run = func(ctx context.Context) (string, error) {
		return r.Key + " is now " + to, m.e.SetPrivate(ctx, r, makePrivate)
	}
	m.confirm, m.modal = o, confirmModal
	return m, nil
}
