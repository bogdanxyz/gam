package hosts

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	repos, err := c.OwnedRepos(context.Background())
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
	repos, err := c.OwnedRepos(context.Background())
	if err != nil || len(repos) != 2 || repos[0].Key != config.HostOf(srv.URL)+":alice/foo" || !repos[1].Fork {
		t.Fatalf("repos=%+v err=%v", repos, err)
	}
	if _, err := c.WhoAmI(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v", err)
	}
}
