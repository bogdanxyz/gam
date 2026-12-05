// Package hosts talks to the GitHub and GitLab REST APIs. It only lists what
// gam needs: who the token belongs to and which repos that account owns.
// Branches come from git, not from these APIs.
package hosts

import (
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

// Repo is a repository owned by an account.
type Repo struct {
	Key           string    `json:"key"`  // "<host>:<owner>/<name>", lower-case
	Path          string    `json:"path"` // "<owner>/<name>" as the host spells it
	Name          string    `json:"name"`
	CloneURL      string    `json:"clone_url"` // HTTPS
	DefaultBranch string    `json:"default_branch"`
	Archived      bool      `json:"archived"`
	Fork          bool      `json:"fork"`
	PushedAt      time.Time `json:"pushed_at"`
	AccountID     string    `json:"account_id"`
}

// Client lists an account's identity and repos.
type Client interface {
	WhoAmI(ctx context.Context) (string, error)
	OwnedRepos(ctx context.Context) ([]Repo, error)
}

// TokenFunc returns a current access token.
type TokenFunc func(ctx context.Context) (string, error)

// ErrUnauthorized means the token was rejected.
var ErrUnauthorized = errors.New("token rejected by host (re-login needed)")

// New returns a client for the account.
func New(acct config.Account, tok TokenFunc, hc *http.Client) Client {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	b := base{acct: acct, tok: tok, hc: hc}
	if acct.Kind == config.KindGitLab {
		b.api = strings.TrimRight(acct.BaseURL, "/") + "/api/v4"
		return &gitlab{b}
	}
	if config.HostOf(acct.BaseURL) == "github.com" {
		b.api = "https://api.github.com"
	} else {
		b.api = strings.TrimRight(acct.BaseURL, "/") + "/api/v3"
	}
	return &github{b}
}

// GitUser is the username git should send alongside a token over HTTPS.
func GitUser(kind string) string {
	if kind == config.KindGitLab {
		return "oauth2"
	}
	return "x-access-token"
}

type base struct {
	acct config.Account
	tok  TokenFunc
	hc   *http.Client
	api  string
}

func (b base) get(ctx context.Context, u string, out any) (http.Header, error) {
	tok, err := b.tok(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "gam")
	resp, err := b.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrUnauthorized
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("%s: HTTP %d: %s", u, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp.Header, json.NewDecoder(resp.Body).Decode(out)
}

type github struct{ base }

func (g *github) WhoAmI(ctx context.Context) (string, error) {
	var u struct {
		Login string `json:"login"`
	}
	_, err := g.get(ctx, g.api+"/user", &u)
	return u.Login, err
}

var linkNext = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

func (g *github) OwnedRepos(ctx context.Context) ([]Repo, error) {
	host := g.acct.Host()
	next := g.api + "/user/repos?affiliation=owner&per_page=100&sort=pushed"
	var res []Repo
	for next != "" {
		var page []struct {
			Name          string    `json:"name"`
			FullName      string    `json:"full_name"`
			CloneURL      string    `json:"clone_url"`
			DefaultBranch string    `json:"default_branch"`
			Archived      bool      `json:"archived"`
			Fork          bool      `json:"fork"`
			PushedAt      time.Time `json:"pushed_at"`
		}
		h, err := g.get(ctx, next, &page)
		if err != nil {
			return nil, err
		}
		for _, r := range page {
			res = append(res, Repo{
				Key: host + ":" + strings.ToLower(r.FullName), Path: r.FullName, Name: r.Name,
				CloneURL: r.CloneURL, DefaultBranch: r.DefaultBranch, Archived: r.Archived,
				Fork: r.Fork, PushedAt: r.PushedAt, AccountID: g.acct.ID,
			})
		}
		next = ""
		if m := linkNext.FindStringSubmatch(h.Get("Link")); m != nil {
			next = m[1]
		}
	}
	return res, nil
}

type gitlab struct{ base }

func (g *gitlab) WhoAmI(ctx context.Context) (string, error) {
	var u struct {
		Username string `json:"username"`
	}
	_, err := g.get(ctx, g.api+"/user", &u)
	return u.Username, err
}

func (g *gitlab) OwnedRepos(ctx context.Context) ([]Repo, error) {
	host := g.acct.Host()
	page := "1"
	var res []Repo
	for page != "" {
		var items []struct {
			Path           string          `json:"path"`
			PathWithNS     string          `json:"path_with_namespace"`
			HTTPURL        string          `json:"http_url_to_repo"`
			DefaultBranch  string          `json:"default_branch"`
			Archived       bool            `json:"archived"`
			ForkedFrom     json.RawMessage `json:"forked_from_project"`
			LastActivityAt time.Time       `json:"last_activity_at"`
		}
		q := url.Values{"owned": {"true"}, "per_page": {"100"}, "page": {page},
			"order_by": {"last_activity_at"}, "simple": {"false"}}
		h, err := g.get(ctx, g.api+"/projects?"+q.Encode(), &items)
		if err != nil {
			return nil, err
		}
		for _, r := range items {
			res = append(res, Repo{
				Key: host + ":" + strings.ToLower(r.PathWithNS), Path: r.PathWithNS, Name: r.Path,
				CloneURL: r.HTTPURL, DefaultBranch: r.DefaultBranch, Archived: r.Archived,
				Fork:     len(r.ForkedFrom) > 0 && string(r.ForkedFrom) != "null",
				PushedAt: r.LastActivityAt, AccountID: g.acct.ID,
			})
		}
		page = h.Get("X-Next-Page")
	}
	return res, nil
}
