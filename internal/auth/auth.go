// Package auth signs accounts in (OAuth device flow or personal access token),
// keeps their tokens in the system keyring and refreshes expiring ones.
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/zalando/go-keyring"

	"gam/internal/config"
)

// Token is what gam stores per account.
type Token struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry,omitempty"`
	Method       string    `json:"method"` // oauth | token
}

// Expired reports whether the token is expired or about to be.
func (t *Token) Expired(now time.Time) bool {
	return !t.Expiry.IsZero() && now.Add(time.Minute).After(t.Expiry)
}

// Store persists tokens by account ID.
type Store interface {
	Get(id string) (*Token, error)
	Set(id string, t *Token) error
	Delete(id string) error
}

// ErrNoToken means the account has no stored token.
var ErrNoToken = errors.New("no token stored — run `gam login` again")

const service = "gam"

// Keyring stores tokens in the Secret Service (GNOME Keyring / KWallet).
type Keyring struct{}

func (Keyring) Get(id string) (*Token, error) {
	s, err := keyring.Get(service, id)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, ErrNoToken
	}
	if err != nil {
		return nil, keyringErr(err)
	}
	var t Token
	if err := json.Unmarshal([]byte(s), &t); err != nil {
		return nil, err
	}
	return &t, nil
}

func (Keyring) Set(id string, t *Token) error {
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return keyringErr(keyring.Set(service, id, string(b)))
}

func (Keyring) Delete(id string) error {
	err := keyring.Delete(service, id)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return keyringErr(err)
}

func keyringErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("keyring: %w (is gnome-keyring or kwallet running? see README)", err)
}

// MemStore is an in-memory Store for tests.
type MemStore struct {
	mu sync.Mutex
	m  map[string]Token
}

func (s *MemStore) Get(id string) (*Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.m[id]
	if !ok {
		return nil, ErrNoToken
	}
	return &t, nil
}

func (s *MemStore) Set(id string, t *Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]Token{}
	}
	s.m[id] = *t
	return nil
}

func (s *MemStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
	return nil
}

// Endpoints are the OAuth URLs for a host.
type Endpoints struct {
	DeviceURL string
	TokenURL  string
	Scopes    string
}

// EndpointsFor returns OAuth endpoints for an account kind and base URL.
func EndpointsFor(kind, baseURL string) Endpoints {
	base := strings.TrimRight(baseURL, "/")
	if kind == config.KindGitLab {
		return Endpoints{
			DeviceURL: base + "/oauth/authorize_device",
			TokenURL:  base + "/oauth/token",
			Scopes:    "read_api read_user write_repository",
		}
	}
	return Endpoints{
		DeviceURL: base + "/login/device/code",
		TokenURL:  base + "/login/oauth/access_token",
		// repo: private repos + push; workflow: push commits touching .github/workflows
		Scopes: "repo workflow",
	}
}

// DeviceCode is shown to the user while they authorise in the browser.
type DeviceCode struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	VerificationURL string `json:"verification_uri_complete"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

type tokenResp struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

func (r tokenResp) token(now time.Time) *Token {
	t := &Token{AccessToken: r.AccessToken, RefreshToken: r.RefreshToken, Method: "oauth"}
	if r.ExpiresIn > 0 {
		t.Expiry = now.Add(time.Duration(r.ExpiresIn) * time.Second)
	}
	return t
}

func postForm(ctx context.Context, hc *http.Client, u string, v url.Values, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(v.Encode()))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return resp.StatusCode, fmt.Errorf("%s: HTTP %d, unreadable response: %w", u, resp.StatusCode, err)
	}
	return resp.StatusCode, nil
}

// StartDevice asks the host for a device code.
func StartDevice(ctx context.Context, hc *http.Client, ep Endpoints, clientID string) (*DeviceCode, error) {
	var dc DeviceCode
	var e tokenResp
	status, err := postForm(ctx, hc, ep.DeviceURL, url.Values{"client_id": {clientID}, "scope": {ep.Scopes}}, &rawBoth{&dc, &e})
	if err != nil {
		return nil, err
	}
	if e.Error != "" || status >= 400 || dc.DeviceCode == "" {
		return nil, fmt.Errorf("device authorization failed (HTTP %d): %s %s", status, e.Error, e.ErrorDesc)
	}
	if dc.Interval <= 0 {
		dc.Interval = 5
	}
	return &dc, nil
}

// rawBoth decodes the same JSON into two structs.
type rawBoth struct{ a, b any }

func (r *rawBoth) UnmarshalJSON(p []byte) error {
	if err := json.Unmarshal(p, r.a); err != nil {
		return err
	}
	return json.Unmarshal(p, r.b)
}

// PollDevice waits until the user authorises (or denies) the device code.
// sleep is injectable for tests.
func PollDevice(ctx context.Context, hc *http.Client, ep Endpoints, clientID string, dc *DeviceCode, sleep func(time.Duration)) (*Token, error) {
	interval := time.Duration(dc.Interval) * time.Second
	deadline := time.Now().Add(time.Duration(dc.ExpiresIn) * time.Second)
	for {
		if dc.ExpiresIn > 0 && time.Now().After(deadline) {
			return nil, errors.New("the code expired before it was entered — run login again")
		}
		sleep(interval)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var r tokenResp
		_, err := postForm(ctx, hc, ep.TokenURL, url.Values{
			"client_id":   {clientID},
			"device_code": {dc.DeviceCode},
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		}, &r)
		if err != nil {
			return nil, err
		}
		switch r.Error {
		case "":
			if r.AccessToken == "" {
				return nil, errors.New("host returned no access token")
			}
			return r.token(time.Now()), nil
		case "authorization_pending":
		case "slow_down":
			interval += 5 * time.Second
		case "access_denied":
			return nil, errors.New("authorization was denied in the browser")
		case "expired_token":
			return nil, errors.New("the code expired before it was entered — run login again")
		default:
			return nil, fmt.Errorf("login failed: %s %s", r.Error, r.ErrorDesc)
		}
	}
}

// Refresh exchanges a refresh token for a new token.
func Refresh(ctx context.Context, hc *http.Client, ep Endpoints, clientID string, old *Token) (*Token, error) {
	var r tokenResp
	status, err := postForm(ctx, hc, ep.TokenURL, url.Values{
		"client_id":     {clientID},
		"grant_type":    {"refresh_token"},
		"refresh_token": {old.RefreshToken},
	}, &r)
	if err != nil {
		return nil, err
	}
	if r.Error != "" || r.AccessToken == "" {
		return nil, fmt.Errorf("%w: refresh failed (HTTP %d): %s", ErrReloginNeeded, status, r.Error)
	}
	t := r.token(time.Now())
	if t.RefreshToken == "" {
		t.RefreshToken = old.RefreshToken
	}
	return t, nil
}

// ErrReloginNeeded marks an account whose credentials no longer work.
var ErrReloginNeeded = errors.New("re-login needed")

// Source hands out valid access tokens for accounts, refreshing and
// persisting them as needed. Safe for concurrent use.
type Source struct {
	Store Store
	Cfg   *config.Config
	HTTP  *http.Client
	mu    sync.Mutex
	locks map[string]*sync.Mutex
	nowFn func() time.Time
}

func (s *Source) lock(id string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locks == nil {
		s.locks = map[string]*sync.Mutex{}
	}
	if s.locks[id] == nil {
		s.locks[id] = &sync.Mutex{}
	}
	return s.locks[id]
}

func (s *Source) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// Token returns a usable access token for acct.
func (s *Source) Token(ctx context.Context, acct config.Account) (string, error) {
	l := s.lock(acct.ID)
	l.Lock()
	defer l.Unlock()
	t, err := s.Store.Get(acct.ID)
	if err != nil {
		if errors.Is(err, ErrNoToken) {
			return "", fmt.Errorf("%w: %v", ErrReloginNeeded, err)
		}
		return "", err
	}
	if !t.Expired(s.now()) {
		return t.AccessToken, nil
	}
	if t.RefreshToken == "" {
		return "", fmt.Errorf("%w: token expired", ErrReloginNeeded)
	}
	hc := s.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	nt, err := Refresh(ctx, hc, EndpointsFor(acct.Kind, acct.BaseURL), s.Cfg.OAuth[acct.Host()], t)
	if err != nil {
		return "", err
	}
	if err := s.Store.Set(acct.ID, nt); err != nil {
		return "", err
	}
	return nt.AccessToken, nil
}
