package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"gam/internal/config"
)

func noSleep(time.Duration) {}

func TestDeviceFlowGitHubStyle(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		switch r.URL.Path {
		case "/login/device/code":
			if r.Form.Get("client_id") != "cid" || r.Form.Get("scope") != "repo workflow" {
				t.Errorf("bad device request %v", r.Form)
			}
			json.NewEncoder(w).Encode(map[string]any{"device_code": "dc", "user_code": "ABCD-1234", "verification_uri": "https://x/device", "expires_in": 900, "interval": 5})
		case "/login/oauth/access_token":
			// GitHub answers "pending" with HTTP 200
			if polls.Add(1) < 3 {
				json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"access_token": "gho_x", "token_type": "bearer"})
		}
	}))
	defer srv.Close()
	ep := EndpointsFor(config.KindGitHub, srv.URL)
	dc, err := StartDevice(context.Background(), srv.Client(), ep, "cid")
	if err != nil || dc.UserCode != "ABCD-1234" {
		t.Fatalf("dc=%+v err=%v", dc, err)
	}
	tok, err := PollDevice(context.Background(), srv.Client(), ep, "cid", dc, noSleep)
	if err != nil || tok.AccessToken != "gho_x" || !tok.Expiry.IsZero() {
		t.Fatalf("tok=%+v err=%v", tok, err)
	}
}

func TestDeviceFlowGitLabStyleAndDenied(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/authorize_device" {
			json.NewEncoder(w).Encode(map[string]any{"device_code": "dc", "user_code": "U", "verification_uri": "v", "expires_in": 300, "interval": 1})
			return
		}
		w.WriteHeader(400) // GitLab answers errors with HTTP 400
		if polls.Add(1) == 1 {
			json.NewEncoder(w).Encode(map[string]any{"error": "slow_down"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"error": "access_denied"})
	}))
	defer srv.Close()
	ep := EndpointsFor(config.KindGitLab, srv.URL)
	dc, err := StartDevice(context.Background(), srv.Client(), ep, "cid")
	if err != nil {
		t.Fatal(err)
	}
	var slept []time.Duration
	_, err = PollDevice(context.Background(), srv.Client(), ep, "cid", dc, func(d time.Duration) { slept = append(slept, d) })
	if err == nil || err.Error() != "authorization was denied in the browser" {
		t.Fatalf("err = %v", err)
	}
	if len(slept) != 2 || slept[1] != slept[0]+5*time.Second {
		t.Fatalf("slow_down not honoured: %v", slept)
	}
}

func TestSourceRefreshesExpiredToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != "r1" || r.Form.Get("client_id") != "glcid" {
			t.Errorf("bad refresh %v", r.Form)
		}
		json.NewEncoder(w).Encode(map[string]any{"access_token": "new", "refresh_token": "r2", "expires_in": 7200})
	}))
	defer srv.Close()
	acct := config.Account{ID: "x/alice", Kind: config.KindGitLab, BaseURL: srv.URL}
	cfg := &config.Config{OAuth: map[string]string{acct.Host(): "glcid"}}
	st := &MemStore{}
	now := time.Now()
	st.Set(acct.ID, &Token{AccessToken: "old", RefreshToken: "r1", Expiry: now.Add(-time.Hour), Method: "oauth"})
	src := &Source{Store: st, Cfg: cfg, HTTP: srv.Client(), nowFn: func() time.Time { return now }}

	tok, err := src.Token(context.Background(), acct)
	if err != nil || tok != "new" {
		t.Fatalf("tok=%q err=%v", tok, err)
	}
	saved, _ := st.Get(acct.ID)
	if saved.RefreshToken != "r2" || saved.AccessToken != "new" {
		t.Fatalf("not persisted: %+v", saved)
	}
}

func TestSourceNeedsReloginWithoutToken(t *testing.T) {
	src := &Source{Store: &MemStore{}, Cfg: &config.Config{}}
	_, err := src.Token(context.Background(), config.Account{ID: "github.com/x"})
	if !errors.Is(err, ErrReloginNeeded) {
		t.Fatalf("err = %v", err)
	}
}
