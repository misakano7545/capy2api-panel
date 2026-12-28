package proxypool

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// fakeJWT builds an unsigned three-segment token carrying the given sub claim.
func fakeJWT(sub string) string {
	h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	var claims string
	if sub == "" {
		claims = `{"azp":"capy://app"}`
	} else {
		claims = `{"azp":"capy://app","sub":"` + sub + `"}`
	}
	p := base64.RawURLEncoding.EncodeToString([]byte(claims))
	return h + "." + p + ".sig"
}

// routeFixture sets up: a direct target, an HTTP forward proxy used as the pool
// node, the pool itself, and a wrapped client. Any request the proxy node
// carries is answered by the proxy fixture regardless of target host.
func routeFixture(t *testing.T) (*Manager, *http.Client, string, *atomic.Int64) {
	t.Helper()
	var proxied atomic.Int64
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		_, _ = io.WriteString(w, "via-proxy")
	}))
	t.Cleanup(proxySrv.Close)

	m := testManager(t, "")
	id := addProxy(t, m, proxySrv.URL)
	probe(t, m, id)
	return m, m.WrapClient(&http.Client{Timeout: 3 * time.Second}), id, &proxied
}

func doGet(t *testing.T, client *http.Client, target string, mutate func(*http.Request)) (string, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		mutate(req)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b), nil
}

func TestWrapClientRoutesByContextUID(t *testing.T) {
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "direct")
	}))
	defer direct.Close()

	m, client, id, proxied := routeFixture(t)
	base := proxied.Load() // probe already went through the fixture once
	if err := m.Bind("user_a", Binding{Mode: "fixed", ProxyID: id}); err != nil {
		t.Fatal(err)
	}
	if err := m.Bind("user_direct", Binding{Mode: "direct"}); err != nil {
		t.Fatal(err)
	}

	// 绑了节点 → 经代理
	body, err := doGet(t, client, direct.URL, func(r *http.Request) {
		*r = *r.WithContext(WithUID(r.Context(), "user_a"))
	})
	if err != nil {
		t.Fatalf("uid routed: %v", err)
	}
	if body != "via-proxy" || proxied.Load() != base+1 {
		t.Fatalf("uid routed body=%q proxied=%d", body, proxied.Load())
	}

	// 显式直连 → 不走代理
	body, err = doGet(t, client, direct.URL, func(r *http.Request) {
		*r = *r.WithContext(WithUID(r.Context(), "user_direct"))
	})
	if err != nil {
		t.Fatalf("direct: %v", err)
	}
	if body != "direct" || proxied.Load() != base+1 {
		t.Fatalf("direct body=%q proxied=%d", body, proxied.Load())
	}

	// 没有身份 → 原样直连
	body, err = doGet(t, client, direct.URL, nil)
	if err != nil {
		t.Fatalf("anonymous: %v", err)
	}
	if body != "direct" || proxied.Load() != base+1 {
		t.Fatalf("anonymous body=%q proxied=%d", body, proxied.Load())
	}
}

func TestWrapClientFallsBackToJWTSubject(t *testing.T) {
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "direct")
	}))
	defer direct.Close()

	m, client, id, proxied := routeFixture(t)
	base := proxied.Load()
	if err := m.Bind("user_jwt", Binding{Mode: "fixed", ProxyID: id}); err != nil {
		t.Fatal(err)
	}

	body, err := doGet(t, client, direct.URL, func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+fakeJWT("user_jwt"))
	})
	if err != nil {
		t.Fatalf("jwt routed: %v", err)
	}
	if body != "via-proxy" || proxied.Load() != base+1 {
		t.Fatalf("jwt routed body=%q proxied=%d", body, proxied.Load())
	}

	// 不是 Clerk 会话 JWT（无 sub / sub 不是 user_ 前缀）→ 不参与选路
	for _, tok := range []string{"opaque-key", fakeJWT(""), fakeJWT("org_x")} {
		body, err = doGet(t, client, direct.URL, func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+tok)
		})
		if err != nil {
			t.Fatalf("token %q: %v", tok, err)
		}
		if body != "direct" {
			t.Fatalf("token %q routed unexpectedly body=%q", tok, body)
		}
	}
	if proxied.Load() != base+1 {
		t.Fatalf("proxied=%d, want %d", proxied.Load(), base+1)
	}
}

func TestWrapClientPinnedProxy(t *testing.T) {
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "direct")
	}))
	defer direct.Close()

	_, client, id, proxied := routeFixture(t)
	base := proxied.Load()

	// 登录这类没有 uid 的出站：钉住节点就必须经它
	body, err := doGet(t, client, direct.URL, func(r *http.Request) {
		*r = *r.WithContext(WithPinnedProxy(r.Context(), id))
	})
	if err != nil {
		t.Fatalf("pinned: %v", err)
	}
	if body != "via-proxy" || proxied.Load() != base+1 {
		t.Fatalf("pinned body=%q proxied=%d", body, proxied.Load())
	}

	// 钉了不存在的节点必须报错，不能静默直连
	if _, err := doGet(t, client, direct.URL, func(r *http.Request) {
		*r = *r.WithContext(WithPinnedProxy(r.Context(), "missing"))
	}); err == nil {
		t.Fatal("pinned missing node: want error, got nil")
	} else if !IsError(err) {
		t.Fatalf("pinned missing node err = %v (%T), want *Error", err, err)
	}
	if proxied.Load() != base+1 {
		t.Fatalf("proxied=%d, want %d", proxied.Load(), base+1)
	}
}

func TestWrapClientNilPoolAndNilManager(t *testing.T) {
	var nilPool *Manager
	base := &http.Client{Timeout: time.Second}
	if got := nilPool.WrapClient(base); got != base {
		t.Fatal("nil manager must return the base client unchanged")
	}
	m := testManager(t, "")
	wrapped := m.WrapClient(base)
	if again := m.WrapClient(wrapped); again != wrapped {
		t.Fatal("wrapping twice must be a no-op")
	}
	if base.Transport != nil {
		t.Fatal("WrapClient must not mutate the base client")
	}
	_ = context.Background()
}

func TestJWTSubject(t *testing.T) {
	cases := map[string]string{
		fakeJWT("user_abc"): "user_abc",
		fakeJWT(""):         "",
		fakeJWT("org_abc"):  "",
		"not-a-jwt":         "",
		"":                  "",
	}
	for tok, want := range cases {
		if got := JWTSubject(tok); got != want {
			t.Errorf("JWTSubject(%.24q) = %q, want %q", tok, got, want)
		}
	}
}
