// Package sysopen opens URLs in the browser and copies text to the clipboard
// using whatever the desktop provides.
package sysopen

import (
	"errors"
	"os"
	"os/exec"
	"strings"
)

// OpenURL opens u with xdg-open (detached, output discarded).
func OpenURL(u string) error {
	if u == "" {
		return errors.New("no web address known for this repo — press r to refresh")
	}
	p, err := exec.LookPath("xdg-open")
	if err != nil {
		return errors.New("xdg-open not found (install xdg-utils)")
	}
	cmd := exec.Command(p, u)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

// ClipboardTool returns the command used for copying, or "" if none exists.
func ClipboardTool() []string {
	candidates := [][]string{{"xclip", "-selection", "clipboard"}, {"xsel", "--clipboard", "--input"}}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		candidates = append([][]string{{"wl-copy"}}, candidates...)
	}
	for _, c := range candidates {
		if _, err := exec.LookPath(c[0]); err == nil {
			return c
		}
	}
	return nil
}

// Copy puts text on the clipboard.
func Copy(text string) error {
	tool := ClipboardTool()
	if tool == nil {
		return errors.New("no clipboard tool found (install wl-clipboard or xclip)")
	}
	cmd := exec.Command(tool[0], tool[1:]...)
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}
