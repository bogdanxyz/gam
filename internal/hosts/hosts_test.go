package hosts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gam/internal/config"
)

func tok(context.Context) (string, error) { return "T", nil }

func TestGitLabPagingAndForks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer T" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Query().Get("page") {
		case "1":
			if r.URL.Query().Get("owned") != "true" {
				t.Error("not filtering owned")
			}
			w.Header().Set("X-Next-Page", "2")
			fmt.Fprint(w, `[{"path":"foo","path_with_namespace":"Alice/foo","http_url_to_repo":"https://gl/alice/foo.git","default_branch":"main","forked_from_project":null}]`)
		case "2":
			w.Header().Set("X-Next-Page", "")
			fmt.Fprint(w, `[{"path":"bar","path_with_namespace":"alice/sub/bar","archived":true,"forked_from_project":{"id":1}}]`)
		}
	}))
	defer srv.Close()
	c := New(config.Account{ID: "a", Kind: config.KindGitLab, BaseURL: srv.URL}, tok, srv.Client())
	repos, err := c.ListRepos(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 2 {
		t.Fatalf("repos = %+v", repos)
	}
	host := config.HostOf(srv.URL)
	if repos[0].Key != host+":alice/foo" || repos[0].Fork || repos[0].Name != "foo" {
		t.Errorf("repo0 = %+v", repos[0])
	}
	if !repos[1].Fork || !repos[1].Archived || repos[1].Key != host+":alice/sub/bar" {
		t.Errorf("repo1 = %+v", repos[1])
	}
}

func TestGitHubLinkPagingAndUnauthorized(t *testing.T) {
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/user/repos":
			if r.URL.Query().Get("page") == "" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/api/v3/user/repos?page=2>; rel="next", <x>; rel="last"`, srvURL))
				fmt.Fprint(w, `[{"name":"Foo","full_name":"alice/Foo","clone_url":"https://github.com/alice/Foo.git","default_branch":"main"}]`)
				return
			}
			fmt.Fprint(w, `[{"name":"b","full_name":"alice/b","fork":true}]`)
		case "/api/v3/user":
			w.WriteHeader(401)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL
	c := New(config.Account{ID: "a", Kind: config.KindGitHub, BaseURL: srv.URL}, tok, srv.Client())
	repos, err := c.ListRepos(context.Background())
	if err != nil || len(repos) != 2 || repos[0].Key != config.HostOf(srv.URL)+":alice/foo" || !repos[1].Fork {
		t.Fatalf("repos=%+v err=%v", repos, err)
	}
	if _, err := c.WhoAmI(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v", err)
	}
}

func TestGiteaOwnedFilterAndCreate(t *testing.T) {
	var created map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/user/repos" && r.Method == http.MethodGet:
			fmt.Fprint(w, `[{"name":"mine","full_name":"alice/mine","clone_url":"https://cb/alice/mine.git","html_url":"https://cb/alice/mine","private":true,"owner":{"login":"Alice"}},
			               {"name":"theirs","full_name":"org/theirs","owner":{"login":"org"}}]`)
		case r.URL.Path == "/api/v1/user/repos" && r.Method == http.MethodPost:
			json.NewDecoder(r.Body).Decode(&created)
			w.WriteHeader(201)
			fmt.Fprint(w, `{"name":"new","full_name":"alice/new","clone_url":"https://cb/alice/new.git","private":true,"owner":{"login":"alice"}}`)
		}
	}))
	defer srv.Close()
	acct := config.Account{ID: "cb/alice", Kind: config.KindGitea, BaseURL: srv.URL, User: "alice"}
	c := New(acct, tok, srv.Client())
	repos, err := c.ListRepos(context.Background())
	if err != nil || len(repos) != 1 || repos[0].Name != "mine" || !repos[0].Private {
		t.Fatalf("owned repos=%+v err=%v", repos, err)
	}
	acct.Include = config.IncludeAll
	if all, _ := New(acct, tok, srv.Client()).ListRepos(context.Background()); len(all) != 2 {
		t.Fatalf("include=all repos=%+v", all)
	}
	r, err := c.CreateRepo(context.Background(), NewRepo{Name: "new", Private: true})
	if err != nil || r.Key != config.HostOf(srv.URL)+":alice/new" || created["private"] != true {
		t.Fatalf("created=%+v r=%+v err=%v", created, r, err)
	}
	if GitUser(acct) != "alice" {
		t.Fatal("gitea git user should be the login")
	}
}

func TestGitLabCreateForbiddenExplainsScope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		fmt.Fprint(w, `{"error":"insufficient_scope"}`)
	}))
	defer srv.Close()
	c := New(config.Account{Kind: config.KindGitLab, BaseURL: srv.URL}, tok, srv.Client())
	_, err := c.CreateRepo(context.Background(), NewRepo{Name: "x"})
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "api") {
		t.Fatalf("err = %v", err)
	}
}

func TestGitLabMembershipScope(t *testing.T) {
	var q string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.RawQuery
		fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()
	New(config.Account{Kind: config.KindGitLab, BaseURL: srv.URL, Include: config.IncludeAll}, tok, srv.Client()).ListRepos(context.Background())
	if !strings.Contains(q, "membership=true") || strings.Contains(q, "owned=true") {
		t.Fatalf("query = %s", q)
	}
}

func TestBranchURL(t *testing.T) {
	r := Repo{WebURL: "https://gitlab.com/a/b"}
	if r.BranchURL(config.KindGitLab, "main") != "https://gitlab.com/a/b/-/tree/main" {
		t.Fatal(r.BranchURL(config.KindGitLab, "main"))
	}
}

func TestSetPrivate(t *testing.T) {
	var method, path string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.EscapedPath()
		json.NewDecoder(r.Body).Decode(&body)
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	repo := Repo{Path: "alice/sub/proj"}
	New(config.Account{Kind: config.KindGitLab, BaseURL: srv.URL}, tok, srv.Client()).SetPrivate(context.Background(), repo, true)
	if method != http.MethodPut || path != "/api/v4/projects/alice%2Fsub%2Fproj" || body["visibility"] != "private" {
		t.Fatalf("gitlab: %s %s %v", method, path, body)
	}
	repo.Path = "alice/foo"
	New(config.Account{Kind: config.KindGitHub, BaseURL: srv.URL}, tok, srv.Client()).SetPrivate(context.Background(), repo, false)
	if method != http.MethodPatch || path != "/api/v3/repos/alice/foo" || body["private"] != false {
		t.Fatalf("github: %s %s %v", method, path, body)
	}
}
