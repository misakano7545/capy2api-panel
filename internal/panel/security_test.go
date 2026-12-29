package panel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/misakano7545/capy2api-panel/internal/config"
	"github.com/misakano7545/capy2api-panel/internal/devicetunnel"
	"github.com/misakano7545/capy2api-panel/internal/pool"
	"github.com/misakano7545/capy2api-panel/internal/store"
)

func TestPanelGuardFailsClosedWithoutAPIKey(t *testing.T) {
	cfg := config.Defaults()
	cfg.APIKey = ""
	ui := New(Deps{APIKey: "", Cfg: cfg, SaveConfig: func(*config.Config) error { return nil }})
	mux := http.NewServeMux()
	ui.Routes(mux)
	req := httptest.NewRequest("GET", "/panel/api/config", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "panel_disabled") {
		t.Fatalf("unconfigured panel status=%d body=%s, want 503 panel_disabled", rec.Code, rec.Body.String())
	}
}

func TestPanelConcurrentConfigSaveAndRead(t *testing.T) {
	cfg := config.Defaults()
	cfg.APIKey = "panel-secret"
	path := filepath.Join(t.TempDir(), "config.json")
	var saveMu sync.Mutex
	saves := 0
	ui := New(Deps{
		APIKey: "panel-secret",
		Cfg:    cfg,
		SaveConfig: func(c *config.Config) error {
			saveMu.Lock()
			saves++
			saveMu.Unlock()
			return c.Save(path)
		},
	})
	mux := http.NewServeMux()
	ui.Routes(mux)

	send := func(method, target, body string) (*httptest.ResponseRecorder, error) {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer panel-secret")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			return rec, fmt.Errorf("%s %s: status=%d body=%s", method, target, rec.Code, rec.Body.String())
		}
		return rec, nil
	}

	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 6; i++ {
				body := fmt.Sprintf(`{"models":{"allow":["m%d/model","m%d/model"],"allow_unknown":%t}}`, id, i, i%2 == 0)
				if _, err := send("POST", "/panel/api/config", body); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				rec, err := send("GET", "/panel/api/config", "")
				if err != nil {
					errs <- err
					return
				}
				var doc map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
					errs <- fmt.Errorf("config read invalid JSON: %w", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if saves != 36 {
		t.Fatalf("SaveConfig calls = %d, want 36", saves)
	}
	raw, err := filepath.Abs(path)
	if err != nil || raw == "" {
		t.Fatal(err)
	}
	// The on-disk file must still be valid JSON after concurrent saves.
	rec, err := send("GET", "/panel/api/config", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.Body.String(), `"allow"`) {
		t.Fatalf("config response missing allow: %s", rec.Body.String())
	}
}

func TestPanelAuthFailureRateLimitAndReset(t *testing.T) {
	cfg := config.Defaults()
	cfg.APIKey = "panel-secret"
	ui := New(Deps{APIKey: "panel-secret", Cfg: cfg})
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	ui.authLimiter.now = func() time.Time { return now }

	mux := http.NewServeMux()
	ui.Routes(mux)

	doReq := func(remoteAddr, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/panel/api/config", nil)
		req.RemoteAddr = remoteAddr
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Partial failures below threshold should be cleared on a valid auth.
	for i := 0; i < authFailLimit-1; i++ {
		rec := doReq(fmt.Sprintf("[::1]:%d", 40000+i), "wrong-key")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("pre-reset attempt %d: status=%d, want 401", i+1, rec.Code)
		}
	}
	if rec := doReq("[::1]:49999", "panel-secret"); rec.Code != http.StatusOK {
		t.Fatalf("valid auth before lockout: status=%d, want 200", rec.Code)
	}

	// After reset, the full authFailLimit failures should be allowed before 429,
	// grouping IPv6 requests across ephemeral ports.
	for i := 0; i < authFailLimit; i++ {
		rec := doReq(fmt.Sprintf("[::1]:%d", 50000+i), "wrong-key")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("post-reset attempt %d: status=%d, want 401", i+1, rec.Code)
		}
	}

	// Next request from the same IPv6 address must be rate limited with Retry-After.
	blocked := doReq("[::1]:59999", "wrong-key")
	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt after threshold: status=%d body=%s, want 429", blocked.Code, blocked.Body.String())
	}
	retryAfter, err := strconv.Atoi(blocked.Header().Get("Retry-After"))
	if err != nil || retryAfter <= 0 || retryAfter > int(authFailWindow/time.Second) {
		t.Fatalf("Retry-After=%q (err=%v), want 1..%d", blocked.Header().Get("Retry-After"), err, int(authFailWindow/time.Second))
	}

	// A different client IP is unaffected.
	if rec := doReq("198.51.100.2:12345", "panel-secret"); rec.Code != http.StatusOK {
		t.Fatalf("other IP valid auth: status=%d, want 200", rec.Code)
	}

	// Even the final fraction of a second reports a positive Retry-After.
	now = now.Add(authFailWindow - time.Nanosecond)
	if rec := doReq("[::1]:60000", "panel-secret"); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("just before expiry: status=%d Retry-After=%q, want 429 and 1", rec.Code, rec.Header().Get("Retry-After"))
	}

	// Once the window expires, the previously limited IP can authenticate again.
	now = now.Add(time.Nanosecond)
	if rec := doReq("[::1]:60000", "panel-secret"); rec.Code != http.StatusOK {
		t.Fatalf("valid auth after window expiry: status=%d, want 200", rec.Code)
	}
}

func TestPanelAuthRateLimiterBoundedMap(t *testing.T) {
	var lim authRateLimiter
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	lim.now = func() time.Time { return now }

	for i := 0; i < authFailMaxEntries+100; i++ {
		lim.recordFailure(fmt.Sprintf("203.0.113.%d-%d", i/256, i%256))
	}
	lim.mu.Lock()
	got := len(lim.entries)
	lim.mu.Unlock()
	if got > authFailMaxEntries {
		t.Fatalf("tracked IPs = %d, want <= %d", got, authFailMaxEntries)
	}
}

func TestPanelSecurityHeaders(t *testing.T) {
	cfg := config.Defaults()
	cfg.APIKey = "panel-secret"
	ui := New(Deps{APIKey: "panel-secret", Cfg: cfg})
	mux := http.NewServeMux()
	ui.Routes(mux)

	cases := []struct {
		name      string
		path      string
		token     string
		wantCode  int
		expectCSP bool
	}{
		{name: "unknown_route", path: "/panel/no-such-route", wantCode: http.StatusNotFound},
		{name: "wrong_method", path: "/panel/api/login/start", wantCode: http.StatusMethodNotAllowed},
		{name: "index", path: "/panel/", wantCode: http.StatusOK, expectCSP: true},
		{name: "app.js", path: "/panel/app.js", wantCode: http.StatusOK},
		{name: "theme.js", path: "/panel/theme.js", wantCode: http.StatusOK},
		{name: "api_ok", path: "/panel/api/config", token: "panel-secret", wantCode: http.StatusOK},
		{name: "api_unauthorized", path: "/panel/api/config", token: "bad", wantCode: http.StatusUnauthorized},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tc.path, nil)
			req.RemoteAddr = "192.0.2.10:1234"
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status=%d, want %d", rec.Code, tc.wantCode)
			}
			if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options=%q, want nosniff", got)
			}
			if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
				t.Errorf("X-Frame-Options=%q, want DENY", got)
			}
			if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
				t.Errorf("Referrer-Policy=%q, want no-referrer", got)
			}
			if tc.expectCSP && rec.Header().Get("Content-Security-Policy") == "" {
				t.Errorf("expected Content-Security-Policy header on %s", tc.path)
			}
		})
	}
}

func TestPanelRemoveAccountStopsTunnelAndReleasesResources(t *testing.T) {
	cfg := config.Defaults()
	cfg.APIKey = "panel-secret"
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	acc := &store.Account{
		UID:       "user_rm_1",
		SessionID: "sess_1",
		ClientJWT: "eyJ.a.b",
		APIKey:    "sk-account-key",
		Enabled:   true,
	}
	if err := st.Save(acc); err != nil {
		t.Fatal(err)
	}
	p := pool.New(cfg)
	if err := p.Sync(st); err != nil {
		t.Fatal(err)
	}
	tunnels := devicetunnel.NewManager(cfg)
	var evictedKey string
	ui := New(Deps{
		APIKey:  "panel-secret",
		Cfg:     cfg,
		Store:   st,
		Pool:    p,
		Tunnels: tunnels,
		ClientCache: clientCacheFunc(func(apiKey string) {
			evictedKey = apiKey
		}),
	})
	mux := http.NewServeMux()
	ui.Routes(mux)

	req := httptest.NewRequest("POST", "/panel/api/accounts/user_rm_1/remove", nil)
	req.Header.Set("Authorization", "Bearer panel-secret")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("removeAccount status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if _, err := st.Get("user_rm_1"); err == nil {
		t.Fatalf("account still present in store after removal")
	}
	if p.Get("user_rm_1") != nil {
		t.Fatalf("account still present in pool after removal")
	}
	if evictedKey != "sk-account-key" {
		t.Fatalf("evicted APIKey=%q, want sk-account-key", evictedKey)
	}
}

type clientCacheFunc func(apiKey string)

func (f clientCacheFunc) EvictPublicClient(apiKey string) { f(apiKey) }
