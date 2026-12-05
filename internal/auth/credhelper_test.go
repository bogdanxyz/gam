package auth

import (
	"strings"
	"testing"

	"gam/internal/config"
)

func TestPickAccount(t *testing.T) {
	work := config.Account{ID: "github.com/alice-work", BaseURL: "https://github.com", User: "alice-work"}
	home := config.Account{ID: "github.com/alice", BaseURL: "https://github.com", User: "alice"}
	gl := config.Account{ID: "gitlab.com/al", BaseURL: "https://gitlab.com", User: "al"}
	accts := []config.Account{home, work, gl}

	req := ReadCredRequest(strings.NewReader("protocol=https\nhost=github.com\npath=alice-work/repo.git\n\nignored=1\n"))
	if req["ignored"] != "" {
		t.Fatal("read past blank line")
	}
	if a, ok := PickAccount(accts, req); !ok || a.ID != work.ID {
		t.Fatalf("by path owner: %+v %v", a, ok)
	}
	if _, ok := PickAccount(accts, CredRequest{"protocol": "https", "host": "github.com", "path": "someorg/x"}); ok {
		t.Fatal("two github accounts and an unknown owner must not guess")
	}
	if a, ok := PickAccount(accts, CredRequest{"protocol": "https", "host": "gitlab.com", "path": "grp/x"}); !ok || a.ID != gl.ID {
		t.Fatal("single account on host should answer")
	}
	if _, ok := PickAccount(accts, CredRequest{"protocol": "ssh", "host": "github.com"}); ok {
		t.Fatal("only https")
	}
	if _, ok := PickAccount(accts, CredRequest{"protocol": "https", "host": "example.com"}); ok {
		t.Fatal("unknown host")
	}
}
