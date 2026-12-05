// Command gam shows your GitHub and GitLab accounts as a navigable tree and
// fast-forwards branches between them. See DESIGN.md.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/term"

	"gam/internal/auth"
	"gam/internal/config"
	"gam/internal/core"
	"gam/internal/hosts"
	"gam/internal/tui"
)

var version = "0.1.0-dev"

const usage = `gam — git account manager

Usage:
  gam                                   open the tree (TUI)
  gam login github|gitlab [flags]       sign in an account (repeat for more accounts)
      --token               use a personal access token instead of the browser
      --base-url URL        self-hosted GitLab, e.g. https://gitlab.example.com
      --client-id ID        OAuth client ID to use (saved to config)
  gam logout <account-id>               forget an account and its token
  gam accounts                          list accounts and token status
  gam version

Config: %s
`

func main() {
	args := os.Args[1:]
	cmd := ""
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "", "tui":
		err = runTUI()
	case "login":
		err = login(args)
	case "logout":
		err = logout(args)
	case "accounts":
		err = accounts()
	case "version", "--version":
		fmt.Println("gam", version)
	case "help", "-h", "--help":
		fmt.Printf(usage, config.DefaultPath())
	default:
		fmt.Fprintf(os.Stderr, usage, config.DefaultPath())
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "gam:", err)
		os.Exit(1)
	}
}

func loadConfig() (*config.Config, string, error) {
	p := config.DefaultPath()
	c, err := config.Load(p)
	return c, p, err
}

func runTUI() error {
	cfg, path, err := loadConfig()
	if err != nil {
		return err
	}
	if len(cfg.Accounts) == 0 {
		fmt.Printf("No accounts yet. Sign one in first:\n\n  gam login github\n  gam login gitlab\n\n(config: %s)\n", path)
		return nil
	}
	e := core.New(cfg, config.DefaultCacheDir(), &auth.Source{Store: auth.Keyring{}, Cfg: cfg})
	e.LoadCache()
	_, err = tea.NewProgram(tui.New(e), tea.WithAltScreen()).Run()
	return err
}

func login(args []string) error {
	kind := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		kind, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	useToken := fs.Bool("token", false, "use a personal access token")
	baseURL := fs.String("base-url", "", "instance URL (self-hosted GitLab)")
	clientID := fs.String("client-id", "", "OAuth client ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if kind == "" && fs.NArg() > 0 {
		kind = fs.Arg(0)
	}
	if kind != config.KindGitHub && kind != config.KindGitLab {
		return errors.New("usage: gam login github|gitlab [--token] [--base-url URL] [--client-id ID]")
	}
	cfg, path, err := loadConfig()
	if err != nil {
		return err
	}
	base := strings.TrimRight(*baseURL, "/")
	if base == "" {
		base = config.DefaultBaseURL(kind)
	}
	host := config.HostOf(base)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var tok *auth.Token
	if *useToken {
		tok, err = promptToken(kind, host)
	} else {
		id := *clientID
		if id == "" {
			id = cfg.OAuth[host]
		}
		if id == "" {
			fmt.Print(oauthSetupHelp(kind, base))
			return fmt.Errorf("no OAuth client ID for %s", host)
		}
		tok, err = deviceLogin(ctx, kind, base, id)
		if err == nil && *clientID != "" {
			cfg.OAuth[host] = *clientID
		}
	}
	if err != nil {
		return err
	}

	probe := config.Account{Kind: kind, BaseURL: base}
	user, err := hosts.New(probe, func(context.Context) (string, error) { return tok.AccessToken, nil }, nil).WhoAmI(ctx)
	if err != nil {
		return fmt.Errorf("token check failed: %w", err)
	}
	acct := config.Account{ID: host + "/" + user, Kind: kind, BaseURL: base, User: user, Auth: tok.Method}
	if err := (auth.Keyring{}).Set(acct.ID, tok); err != nil {
		return err
	}
	cfg.Upsert(acct)
	if err := cfg.Save(path); err != nil {
		return err
	}
	fmt.Printf("✓ Signed in as %s\n", acct.ID)
	return nil
}

func deviceLogin(ctx context.Context, kind, base, clientID string) (*auth.Token, error) {
	ep := auth.EndpointsFor(kind, base)
	hc := &http.Client{Timeout: 30 * time.Second}
	dc, err := auth.StartDevice(ctx, hc, ep, clientID)
	if err != nil {
		return nil, err
	}
	open := dc.VerificationURI
	if dc.VerificationURL != "" {
		open = dc.VerificationURL
	}
	fmt.Printf("\n  1. Open      %s\n  2. Sign in as the account you want to add\n  3. Enter     %s\n\nWaiting for you to authorise in the browser… (Ctrl+C to abort)\n",
		dc.VerificationURI, dc.UserCode)
	if p, err := exec.LookPath("xdg-open"); err == nil {
		c := exec.Command(p, open)
		c.Stdout, c.Stderr = nil, nil
		_ = c.Start()
	}
	return auth.PollDevice(ctx, hc, ep, clientID, dc, func(d time.Duration) {
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
	})
}

func promptToken(kind, host string) (*auth.Token, error) {
	scopes := "repo, workflow (classic) — or fine-grained: Contents read/write, Metadata read"
	if kind == config.KindGitLab {
		scopes = "read_api, read_user, write_repository"
	}
	fmt.Printf("Personal access token for %s\n  needs scopes: %s\nToken (input hidden): ", host, scopes)
	var raw string
	if term.IsTerminal(int(os.Stdin.Fd())) {
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Println()
		if err != nil {
			return nil, err
		}
		raw = string(b)
	} else {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return nil, err
		}
		raw = line
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("no token entered")
	}
	return &auth.Token{AccessToken: raw, Method: "token"}, nil
}

func oauthSetupHelp(kind, base string) string {
	if kind == config.KindGitLab {
		return fmt.Sprintf(`
gam needs an OAuth application on %[1]s (one-time, ~2 minutes):

  1. Open %[1]s/-/user_settings/applications  →  "Add new application"
       Name:          gam
       Redirect URI:  http://127.0.0.1/    (not used by the device flow)
       Confidential:  UNticked
       Scopes:        read_api, read_user, write_repository
  2. Save and copy the "Application ID".
  3. Run:  gam login gitlab --client-id <Application ID>%[2]s

Or skip this and use a personal access token:  gam login gitlab --token%[2]s

`, base, baseFlag(base, config.KindGitLab))
	}
	return `
gam needs a GitHub OAuth App (one-time, ~2 minutes):

  1. Open https://github.com/settings/applications/new
       Application name:            gam
       Homepage URL:                https://github.com   (anything)
       Authorization callback URL:  http://127.0.0.1/    (not used)
       Enable Device Flow:          ticked
  2. Register and copy the "Client ID" (no secret needed).
  3. Run:  gam login github --client-id <Client ID>

Or skip this and use a personal access token:  gam login github --token

`
}

func baseFlag(base, kind string) string {
	if base == config.DefaultBaseURL(kind) {
		return ""
	}
	return " --base-url " + base
}

func logout(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: gam logout <account-id>   (see `gam accounts`)")
	}
	cfg, path, err := loadConfig()
	if err != nil {
		return err
	}
	id := args[0]
	if !cfg.Remove(id) {
		return fmt.Errorf("no account %q", id)
	}
	if err := (auth.Keyring{}).Delete(id); err != nil {
		return err
	}
	if err := cfg.Save(path); err != nil {
		return err
	}
	fmt.Println("✓ Signed out", id)
	return nil
}

func accounts() error {
	cfg, path, err := loadConfig()
	if err != nil {
		return err
	}
	if len(cfg.Accounts) == 0 {
		fmt.Println("No accounts. Run `gam login github` or `gam login gitlab`.")
		return nil
	}
	kr := auth.Keyring{}
	for _, a := range cfg.Accounts {
		status := "ok"
		t, err := kr.Get(a.ID)
		switch {
		case errors.Is(err, auth.ErrNoToken):
			status = "no token — run gam login " + a.Kind
		case err != nil:
			status = err.Error()
		case t.Expired(time.Now()) && t.RefreshToken == "":
			status = "expired — run gam login " + a.Kind
		case t.Expired(time.Now()):
			status = "expired (will refresh)"
		}
		fmt.Printf("%-32s %-7s %-6s %s\n", a.ID, a.Kind, a.Auth, status)
	}
	fmt.Println("\nconfig:", path)
	return nil
}
