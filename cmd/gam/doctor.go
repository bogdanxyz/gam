package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"gam/internal/auth"
	"gam/internal/config"
	"gam/internal/hosts"
	"gam/internal/localscan"
	"gam/internal/sysopen"
)

func runCmd(args ...string) (string, error) {
	out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func shellJoin(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " !$'\"*") {
			q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		} else {
			q[i] = a
		}
	}
	return strings.Join(q, " ")
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type checker struct{ problems int }

func (c *checker) ok(msg string)   { fmt.Println("  ✓", msg) }
func (c *checker) warn(msg string) { fmt.Println("  !", msg) }
func (c *checker) bad(msg string)  { fmt.Println("  ✗", msg); c.problems++ }

// sshKeyPage is where a user adds an SSH key on a host.
func sshKeyPage(a config.Account) string {
	base := strings.TrimRight(a.BaseURL, "/")
	switch a.Kind {
	case config.KindGitLab:
		return base + "/-/user_settings/ssh_keys"
	case config.KindGitea:
		return base + "/user/settings/keys"
	}
	return base + "/settings/ssh/new"
}

func doctor() error {
	c := &checker{}
	fmt.Println("gam", version)

	fmt.Println("\nTools")
	if out, err := runCmd("git", "--version"); err != nil {
		c.bad("git not found")
	} else {
		c.ok(out)
	}
	if _, err := exec.LookPath("xdg-open"); err != nil {
		c.warn("xdg-open missing — `o` (open in browser) won't work (install xdg-utils)")
	} else {
		c.ok("xdg-open available")
	}
	if t := sysopen.ClipboardTool(); t == nil {
		c.warn("no clipboard tool — `y` (copy URL) won't work (install wl-clipboard or xclip)")
	} else {
		c.ok("clipboard: " + t[0])
	}

	cfg, path, err := loadConfig()
	if err != nil {
		c.bad("config: " + err.Error())
		return errors.New("fix the config first")
	}
	fmt.Println("\nConfig  " + path)
	for _, r := range cfg.ScanRoots {
		if _, err := os.Stat(localscan.ExpandHome(r)); err != nil {
			c.warn("scan root " + r + " does not exist")
		} else {
			c.ok("scan root " + r)
		}
	}
	if len(cfg.Accounts) == 0 {
		c.bad("no accounts — run `gam login github`")
	}

	fmt.Println("\nAccounts")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	src := &auth.Source{Store: auth.Keyring{}, Cfg: cfg}
	for _, a := range cfg.Accounts {
		tok, err := src.Token(ctx, a)
		if err != nil {
			c.bad(a.ID + ": " + err.Error())
			continue
		}
		user, err := hosts.New(a, func(context.Context) (string, error) { return tok, nil }, nil).WhoAmI(ctx)
		switch {
		case err != nil:
			c.bad(a.ID + ": " + err.Error())
		case !strings.EqualFold(user, a.User):
			c.bad(fmt.Sprintf("%s: token belongs to %q — run `gam login %s` again", a.ID, user, a.Kind))
		default:
			c.ok(a.ID + ": token works (" + a.Auth + ")")
		}
	}

	fmt.Println("\nSSH (used when pushing from your local clones)")
	if os.Getenv("SSH_AUTH_SOCK") == "" {
		c.warn("no ssh-agent — keys with a passphrase can't be used from gam (run `eval $(ssh-agent)` and `ssh-add`)")
	}
	seen := map[string]bool{}
	for _, a := range cfg.Accounts {
		h := a.Host()
		if seen[h] {
			continue
		}
		seen[h] = true
		out, _ := runCmd("ssh", "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=8", "git@"+h)
		low := strings.ToLower(out)
		switch {
		case strings.Contains(low, "successfully authenticated") || strings.Contains(low, "welcome") || strings.HasPrefix(low, "hi "):
			c.ok(h + ": " + firstLine(out))
		case strings.Contains(low, "permission denied"):
			c.warn(h + ": your SSH key is not on this host — add ~/.ssh/id_*.pub at " + sshKeyPage(a) +
				"  (or use HTTPS with `gam setup-git`)")
		case strings.Contains(low, "host key verification failed"):
			c.warn(h + ": host key unknown — run `ssh -T git@" + h + "` once and verify the fingerprint")
		default:
			c.warn(h + ": " + firstLine(out))
		}
	}

	fmt.Println("\nGit HTTPS credentials")
	if out, _ := runCmd("git", "config", "--global", "--get-regexp", `^credential\..*helper$`); strings.Contains(out, "gam credential") {
		c.ok("git uses `gam credential` for HTTPS")
	} else {
		c.warn("plain git doesn't use gam's tokens — optional: `gam setup-git --apply`")
	}

	fmt.Println()
	if c.problems > 0 {
		return fmt.Errorf("%d problem(s) found", c.problems)
	}
	fmt.Println("All essential checks passed.")
	return nil
}
