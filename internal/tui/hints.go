package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// hint is one entry of the always-visible hotkey legend.
type hint struct {
	key   string
	label string
}

var (
	stKey  = lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(lipgloss.Color("13")).Bold(true)
	stHint = lipgloss.NewStyle().Foreground(lipgloss.Color("7"))
)

// hints lists the keys that do something right now: dialog answers when a
// dialog is open, otherwise actions for the selected row, then global keys.
func (m Model) hints() []hint {
	switch m.modal {
	case confirmModal:
		return []hint{{"y", "yes, do it"}, {"any other key", "cancel"}}
	case chooseModal:
		return []hint{{fmt.Sprintf("1-%d", len(m.choices)), "choose"}, {"esc", "cancel"}}
	case inputModal:
		return []hint{{"enter", "save"}, {"esc", "cancel"}}
	case detailsModal:
		return []hint{{"↑↓", "scroll"}, {"esc", "close"}}
	case settingsModal:
		return []hint{{"↑↓", "move"}, {"enter", "change"}, {"esc", "close"}}
	case helpModal, errorModal:
		return []hint{{"any key", "close"}}
	}
	if m.filtering {
		return []hint{{"type", "to filter"}, {"enter", "keep filter"}, {"esc", "clear"}}
	}

	var hs []hint
	if cur, ok := m.current(); ok {
		switch cur.kind {
		case acctRow:
			hs = append(hs, hint{"enter", "open/close"}, hint{"r", "refresh"})
		case repoRow:
			hs = append(hs, hint{"enter", "open/close"}, hint{"s", "sync"}, hint{"M", "mirror"},
				hint{"c", "clone"}, hint{"v", "private/public"}, hint{"o", "web"}, hint{"y", "copy url"})
		case branchRow:
			if m.mark != nil {
				hs = append(hs, hint{"m", "merge here"})
			}
			hs = append(hs, hint{"p", "push"}, hint{"u", "pull"})
			if m.mark == nil {
				hs = append(hs, hint{"m", "mark for merge"})
			}
			hs = append(hs, hint{"d", "details"}, hint{"b", "new branch"}, hint{"D", "delete"}, hint{"o", "web"})
		}
	}
	if m.mark != nil || m.filter.Value() != "" {
		hs = append(hs, hint{"esc", "clear"})
	}
	return append(hs, hint{"/", "filter"}, hint{"F", "fetch all"}, hint{"!", "attention"},
		hint{"S", "settings"}, hint{"?", "help"}, hint{"q", "quit"})
}

// hintLines renders the legend, wrapped onto as many lines as it needs (max 2).
func (m Model) hintLines() []string {
	if m.e.Cfg.HideHints && m.modal == noModal && !m.filtering {
		return []string{stDim.Render("press ? for keys · S settings")}
	}
	var lines []string
	cur, w := "", 0
	for _, h := range m.hints() {
		item := stKey.Render(" "+h.key+" ") + " " + stHint.Render(h.label)
		iw := ansi.StringWidth(h.key) + 3 + ansi.StringWidth(h.label)
		if w > 0 && w+2+iw > m.width {
			lines = append(lines, cur)
			if len(lines) == 2 {
				return lines
			}
			cur, w = "", 0
		}
		if w > 0 {
			cur += "  "
			w += 2
		}
		cur += item
		w += iw
	}
	return append(lines, cur)
}

func (m Model) legend() string { return strings.Join(m.hintLines(), "\n") }
