package auth

import (
	"bufio"
	"io"
	"strings"

	"gam/internal/config"
)

// CredRequest is what git sends to a credential helper.
type CredRequest map[string]string

// ReadCredRequest parses git's key=value lines up to a blank line or EOF.
func ReadCredRequest(r io.Reader) CredRequest {
	req := CredRequest{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			req[k] = v
		}
	}
	return req
}

// PickAccount chooses which account answers a credential request. With
// credential.useHttpPath the path's owner selects among several accounts on
// one host; otherwise the request's username, then the only account on the
// host, wins. ok is false when gam has nothing to offer.
func PickAccount(accts []config.Account, req CredRequest) (config.Account, bool) {
	if req["protocol"] != "" && req["protocol"] != "https" {
		return config.Account{}, false
	}
	host := strings.ToLower(req["host"])
	if h, _, ok := strings.Cut(host, ":"); ok {
		host = h
	}
	var onHost []config.Account
	for _, a := range accts {
		if a.Host() == host {
			onHost = append(onHost, a)
		}
	}
	if len(onHost) == 0 {
		return config.Account{}, false
	}
	owner, _, _ := strings.Cut(strings.TrimPrefix(req["path"], "/"), "/")
	for _, want := range []string{owner, req["username"]} {
		if want == "" {
			continue
		}
		for _, a := range onHost {
			if strings.EqualFold(a.User, want) {
				return a, true
			}
		}
	}
	if len(onHost) == 1 {
		return onHost[0], true
	}
	return config.Account{}, false
}
