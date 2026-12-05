// Package hosts talks to the GitHub, GitLab and Gitea/Forgejo REST APIs. It
// only does what gam needs: who the token belongs to, which repos the account
// can see, and creating a repo. Branches come from git, not from these APIs.
package hosts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"gam/internal/config"
)

// Repo is a repository visible to an account.
type Repo struct {
	Key           string    `json:"key"`  // "<host>:<owner>/<name>", lower-case
	Path          string    `json:"path"` // "<owner>/<name>" as the host spells it
	Name          string    `json:"name"`
	CloneURL      string    `json:"clone_url"` // HTTPS
	SSHURL        string    `json:"ssh_url,omitempty"`
	WebURL        string    `json:"web_url,omitempty"`
	DefaultBranch string    `json:"default_branch"`
	Archived      bool      `json:"archived"`
	Fork          bool      `json:"fork"`
	Private       bool      `json:"private"`
	PushedAt      time.Time `json:"pushed_at"`
	AccountID     string    `json:"account_id"`
}

// BranchURL is the web page of a branch (or the repo when branch is empty).
func (r Repo) BranchURL(kind, branch string) string {
	if r.WebURL == "" || branch == "" {
		return r.WebURL
	}
	switch kind {
	case config.KindGitLab:
		return r.WebURL + "/-/tree/" + branch
	case config.KindGitea:
		return r.WebURL + "/src/branch/" + branch
	}
	return r.WebURL + "/tree/" + branch
}

// NewRepo describes a repo to create.
type NewRepo struct {
	Name        string
	Private     bool
	Description string
}

// Client lists an account's identity and repos, and creates repos.
type Client interface {
	WhoAmI(ctx context.Context) (string, error)
	ListRepos(ctx context.Context) ([]Repo, error)
	CreateRepo(ctx context.Context, r NewRepo) (Repo, error)
	SetPrivate(ctx context.Context, r Repo, private bool) error
}

// TokenFunc returns a current access token.
type TokenFunc func(ctx context.Context) (string, error)

// ErrUnauthorized means the token was rejected.
var ErrUnauthorized = errors.New("token rejected by host (re-login needed)")

// ErrForbidden means the token works but lacks a permission.
var ErrForbidden = errors.New("the token is not allowed to do this")

// New returns a client for the account.
func New(acct config.Account, tok TokenFunc, hc *http.Client) Client {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	b := base{acct: acct, tok: tok, hc: hc}
	base := strings.TrimRight(acct.BaseURL, "/")
	switch acct.Kind {
	case config.KindGitLab:
		b.api = base + "/api/v4"
		return &gitlab{b}
	case config.KindGitea:
		b.api = base + "/api/v1"
		return &gitea{b}
	}
	if config.HostOf(acct.BaseURL) == "github.com" {
		b.api = "https://api.github.com"
	} else {
		b.api = base + "/api/v3"
	}
	return &github{b}
}

// GitUser is the username git should send alongside a token over HTTPS.
func GitUser(acct config.Account) string {
	switch acct.Kind {
	case config.KindGitLab:
		return "oauth2"
	case config.KindGitea:
		return acct.User
	}
	return "x-access-token"
}

type base struct {
	acct config.Account
	tok  TokenFunc
	hc   *http.Client
	api  string
}

func (b base) do(ctx context.Context, method, u string, body, out any) (http.Header, error) {
	tok, err := b.tok(ctx)
	if err != nil {
		return nil, err
	}
	var rd io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "gam")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrUnauthorized
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		detail := apiMessage(msg)
		if resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w (HTTP 403): %s", ErrForbidden, detail)
		}
		return nil, fmt.Errorf("%s %s: HTTP %d: %s", method, u, resp.StatusCode, detail)
	}
	if out == nil {
		return resp.Header, nil
	}
	return resp.Header, json.NewDecoder(resp.Body).Decode(out)
}

// apiMessage pulls a readable message out of an API error body.
func apiMessage(b []byte) string {
	var m struct {
		Message any `json:"message"`
		Error   any `json:"error"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(b, &m) == nil {
		var parts []string
		for _, v := range []any{m.Message, m.Error} {
			if v != nil {
				parts = append(parts, fmt.Sprint(v))
			}
		}
		for _, e := range m.Errors {
			if e.Message != "" {
				parts = append(parts, e.Message)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "; ")
		}
	}
	return strings.TrimSpace(string(b))
}

func (b base) get(ctx context.Context, u string, out any) (http.Header, error) {
	return b.do(ctx, http.MethodGet, u, nil, out)
}

func (b base) all() bool { return b.acct.Include == config.IncludeAll }

var linkNext = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

func nextLink(h http.Header) string {
	if m := linkNext.FindStringSubmatch(h.Get("Link")); m != nil {
		return m[1]
	}
	return ""
}

// ---- GitHub ---------------------------------------------------------------

type github struct{ base }

type ghRepo struct {
	Name          string    `json:"name"`
	FullName      string    `json:"full_name"`
	CloneURL      string    `json:"clone_url"`
	SSHURL        string    `json:"ssh_url"`
	HTMLURL       string    `json:"html_url"`
	DefaultBranch string    `json:"default_branch"`
	Archived      bool      `json:"archived"`
	Fork          bool      `json:"fork"`
	Private       bool      `json:"private"`
	PushedAt      time.Time `json:"pushed_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func (r ghRepo) repo(host, acctID string) Repo {
	pushed := r.PushedAt
	if pushed.IsZero() {
		pushed = r.UpdatedAt
	}
	return Repo{
		Key: host + ":" + strings.ToLower(r.FullName), Path: r.FullName, Name: r.Name,
		CloneURL: r.CloneURL, SSHURL: r.SSHURL, WebURL: r.HTMLURL, DefaultBranch: r.DefaultBranch,
		Archived: r.Archived, Fork: r.Fork, Private: r.Private, PushedAt: pushed, AccountID: acctID,
	}
}

func (g *github) WhoAmI(ctx context.Context) (string, error) {
	var u struct {
		Login string `json:"login"`
	}
	_, err := g.get(ctx, g.api+"/user", &u)
	return u.Login, err
}

func (g *github) ListRepos(ctx context.Context) ([]Repo, error) {
	aff := "owner"
	if g.all() {
		aff = "owner,collaborator,organization_member"
	}
	next := g.api + "/user/repos?per_page=100&sort=pushed&affiliation=" + aff
	var res []Repo
	for next != "" {
		var page []ghRepo
		h, err := g.get(ctx, next, &page)
		if err != nil {
			return nil, err
		}
		for _, r := range page {
			res = append(res, r.repo(g.acct.Host(), g.acct.ID))
		}
		next = nextLink(h)
	}
	return res, nil
}

func (g *github) CreateRepo(ctx context.Context, n NewRepo) (Repo, error) {
	var r ghRepo
	_, err := g.do(ctx, http.MethodPost, g.api+"/user/repos",
		map[string]any{"name": n.Name, "private": n.Private, "description": n.Description}, &r)
	if err != nil {
		return Repo{}, err
	}
	return r.repo(g.acct.Host(), g.acct.ID), nil
}

// ---- GitLab ---------------------------------------------------------------

type gitlab struct{ base }

type glProject struct {
	Path           string          `json:"path"`
	PathWithNS     string          `json:"path_with_namespace"`
	HTTPURL        string          `json:"http_url_to_repo"`
	SSHURL         string          `json:"ssh_url_to_repo"`
	WebURL         string          `json:"web_url"`
	DefaultBranch  string          `json:"default_branch"`
	Archived       bool            `json:"archived"`
	Visibility     string          `json:"visibility"`
	ForkedFrom     json.RawMessage `json:"forked_from_project"`
	LastActivityAt time.Time       `json:"last_activity_at"`
}

func (r glProject) repo(host, acctID string) Repo {
	def := r.DefaultBranch
	if def == "" {
		def = "main"
	}
	return Repo{
		Key: host + ":" + strings.ToLower(r.PathWithNS), Path: r.PathWithNS, Name: r.Path,
		CloneURL: r.HTTPURL, SSHURL: r.SSHURL, WebURL: r.WebURL, DefaultBranch: def,
		Archived: r.Archived, Private: r.Visibility != "public",
		Fork:     len(r.ForkedFrom) > 0 && string(r.ForkedFrom) != "null",
		PushedAt: r.LastActivityAt, AccountID: acctID,
	}
}

func (g *gitlab) WhoAmI(ctx context.Context) (string, error) {
	var u struct {
		Username string `json:"username"`
	}
	_, err := g.get(ctx, g.api+"/user", &u)
	return u.Username, err
}

func (g *gitlab) ListRepos(ctx context.Context) ([]Repo, error) {
	page := "1"
	var res []Repo
	for page != "" {
		q := url.Values{"per_page": {"100"}, "page": {page}, "order_by": {"last_activity_at"}}
		if g.all() {
			q.Set("membership", "true")
		} else {
			q.Set("owned", "true")
		}
		var items []glProject
		h, err := g.get(ctx, g.api+"/projects?"+q.Encode(), &items)
		if err != nil {
			return nil, err
		}
		for _, r := range items {
			res = append(res, r.repo(g.acct.Host(), g.acct.ID))
		}
		page = h.Get("X-Next-Page")
	}
	return res, nil
}

func (g *gitlab) CreateRepo(ctx context.Context, n NewRepo) (Repo, error) {
	vis := "public"
	if n.Private {
		vis = "private"
	}
	var r glProject
	_, err := g.do(ctx, http.MethodPost, g.api+"/projects",
		map[string]any{"name": n.Name, "path": n.Name, "visibility": vis, "description": n.Description}, &r)
	if errors.Is(err, ErrForbidden) {
		return Repo{}, fmt.Errorf("%w — GitLab needs a token with the `api` scope to create projects (or create it in the browser)", err)
	}
	if err != nil {
		return Repo{}, err
	}
	return r.repo(g.acct.Host(), g.acct.ID), nil
}

// ---- Gitea / Forgejo / Codeberg -------------------------------------------

type gitea struct{ base }

type gtRepo struct {
	ghRepo
	Owner struct {
		Login string `json:"login"`
	} `json:"owner"`
}

func (g *gitea) WhoAmI(ctx context.Context) (string, error) {
	var u struct {
		Login string `json:"login"`
	}
	_, err := g.get(ctx, g.api+"/user", &u)
	return u.Login, err
}

func (g *gitea) ListRepos(ctx context.Context) ([]Repo, error) {
	next := g.api + "/user/repos?limit=50&page=1"
	var res []Repo
	for next != "" {
		var page []gtRepo
		h, err := g.get(ctx, next, &page)
		if err != nil {
			return nil, err
		}
		for _, r := range page {
			if !g.all() && !strings.EqualFold(r.Owner.Login, g.acct.User) {
				continue
			}
			res = append(res, r.repo(g.acct.Host(), g.acct.ID))
		}
		next = nextLink(h)
		if len(page) == 0 {
			next = ""
		}
	}
	return res, nil
}

func (g *gitea) CreateRepo(ctx context.Context, n NewRepo) (Repo, error) {
	var r gtRepo
	_, err := g.do(ctx, http.MethodPost, g.api+"/user/repos",
		map[string]any{"name": n.Name, "private": n.Private, "description": n.Description}, &r)
	if err != nil {
		return Repo{}, err
	}
	return r.repo(g.acct.Host(), g.acct.ID), nil
}

// ---- visibility -------------------------------------------------------------

func (g *github) SetPrivate(ctx context.Context, r Repo, private bool) error {
	_, err := g.do(ctx, http.MethodPatch, g.api+"/repos/"+r.Path, map[string]any{"private": private}, nil)
	return err
}

func (g *gitlab) SetPrivate(ctx context.Context, r Repo, private bool) error {
	vis := "public"
	if private {
		vis = "private"
	}
	_, err := g.do(ctx, http.MethodPut, g.api+"/projects/"+url.PathEscape(r.Path), map[string]any{"visibility": vis}, nil)
	if errors.Is(err, ErrForbidden) {
		return fmt.Errorf("%w — GitLab needs a token with the `api` scope to change visibility (or change it in the project settings)", err)
	}
	return err
}

func (g *gitea) SetPrivate(ctx context.Context, r Repo, private bool) error {
	_, err := g.do(ctx, http.MethodPatch, g.api+"/repos/"+r.Path, map[string]any{"private": private}, nil)
	return err
}
