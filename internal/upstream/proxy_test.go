package upstream

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/misakano7545/capy2api-panel/internal/config"
	"github.com/misakano7545/capy2api-panel/internal/proxypool"
)

// TestClientProxyPoolRoutesPerAccount proves the upstream client actually sends
// its business-API calls through the account's bound proxy once a pool is
// attached, and that a direct binding bypasses the pool.
func TestClientProxyPoolRoutesPerAccount(t *testing.T) {
	var proxied atomic.Int64
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"user_1","email":"a@example.com"}`)
	}))
	defer proxySrv.Close()

	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"user_1","email":"direct@example.com"}`)
	}))
	defer direct.Close()

	cfg := config.Defaults()
	cfg.API.Base = direct.URL
	cfg.Upstream.HeaderTimeout = 0

	pools, err := proxypool.New(t.TempDir()+"/proxy-pool.json", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pools.Close()
	// Health URL unused beyond the probe fixture: the fake proxy answers anything.
	if err := pools.Configure(proxypool.Settings{
		URL: "http://health.invalid/", IntervalSeconds: 60, TimeoutSeconds: 5,
		FailureThreshold: 3, SuccessThreshold: 2,
	}); err != nil {
		t.Fatal(err)
	}
	res, err := pools.Import(proxySrv.URL)
	if err != nil || len(res) != 1 || res[0].Status != "added" {
		t.Fatalf("import: %+v, %v", res, err)
	}
	id := res[0].ID
	if err := pools.Probe(context.Background(), id); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if err := pools.Bind("user_1", proxypool.Binding{Mode: "fixed", ProxyID: id}); err != nil {
		t.Fatal(err)
	}
	if err := pools.Bind("user_2", proxypool.Binding{Mode: "direct"}); err != nil {
		t.Fatal(err)
	}

	c := NewClient(cfg)
	c.SetProxyPool(pools)

	me, err := c.GetMe(proxypool.WithUID(context.Background(), "user_1"), "jwt")
	if err != nil {
		t.Fatalf("GetMe via proxy: %v", err)
	}
	if me.Email != "a@example.com" || proxied.Load() == 0 {
		t.Fatalf("bound account did not go through proxy: email=%q proxied=%d", me.Email, proxied.Load())
	}

	me, err = c.GetMe(proxypool.WithUID(context.Background(), "user_2"), "jwt")
	if err != nil {
		t.Fatalf("GetMe direct: %v", err)
	}
	if me.Email != "direct@example.com" {
		t.Fatalf("direct-bound account went through proxy: email=%q", me.Email)
	}

	// No identity in context: the Authorization JWT's sub claim selects the exit.
	before := proxied.Load()
	tok := "eyJhbGciOiJSUzI1NiJ9." + b64(`{"azp":"capy://app","sub":"user_1"}`) + ".sig"
	if _, err := c.GetMe(context.Background(), tok); err != nil {
		t.Fatalf("GetMe jwt sub: %v", err)
	}
	if proxied.Load() == before {
		t.Fatal("JWT sub claim did not select the account's proxy")
	}
}

func b64(s string) string {
	const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	var out []byte
	for i := 0; i < len(s); i += 3 {
		var b [3]byte
		n := copy(b[:], s[i:])
		out = append(out, alpha[b[0]>>2])
		out = append(out, alpha[(b[0]&3)<<4|b[1]>>4])
		if n > 1 {
			out = append(out, alpha[(b[1]&15)<<2|b[2]>>6])
		}
		if n > 2 {
			out = append(out, alpha[b[2]&63])
		}
	}
	return string(out)
}
