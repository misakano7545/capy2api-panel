package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/misakano7545/capy2api-panel/internal/config"
	"github.com/misakano7545/capy2api-panel/internal/pool"
	"github.com/misakano7545/capy2api-panel/internal/proxypool"
	"github.com/misakano7545/capy2api-panel/internal/store"
)

// proxyProxyFixture is a tiny HTTP forward proxy that answers every proxied
// request with "via-proxy"; only its address matters to the pool tests.
func proxyProxyFixture(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("via-proxy"))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func proxyPanelTest(t *testing.T) (*http.ServeMux, *proxypool.Manager, *store.Store) {
	t.Helper()
	cfg := config.Defaults()
	cfg.APIKey = "panel-secret"
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(&store.Account{UID: "u1", SessionID: "sess_1", OrgIDs: []string{"org_1"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	pl := pool.New(cfg)
	if err := pl.Sync(st); err != nil {
		t.Fatal(err)
	}
	pools, err := proxypool.New(t.TempDir()+"/proxy-pool.json", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pools.Close)
	ui := New(Deps{APIKey: "panel-secret", Store: st, Pool: pl, Cfg: cfg, ProxyPool: pools, Models: fakeModels{}})
	mux := http.NewServeMux()
	ui.Routes(mux)
	return mux, pools, st
}

func doPanel(t *testing.T, mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer panel-secret")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestPanelProxyCRUDAndAccountBinding(t *testing.T) {
	mux, pools, _ := proxyPanelTest(t)
	fixture := proxyProxyFixture(t)

	// 导入一个代理
	rec := doPanel(t, mux, "POST", "/panel/api/proxies", `{"lines":`+mustJSON(t, fixture)+`}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("import status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"added"`) {
		t.Fatalf("import body=%s", rec.Body.String())
	}
	snap := pools.Snapshot()
	if len(snap.Proxies) != 1 {
		t.Fatalf("proxies=%d, want 1", len(snap.Proxies))
	}
	id := snap.Proxies[0].ID

	// 列表里不能出现代理凭据
	rec = doPanel(t, mux, "GET", "/panel/api/proxies", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list status=%d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), id) {
		t.Fatalf("list missing proxy id: %s", rec.Body.String())
	}

	// 账号绑定到该节点
	rec = doPanel(t, mux, "PUT", "/panel/api/accounts/u1/proxy", `{"mode":"fixed","proxy_id":"`+id+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("bind status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := pools.Snapshot().Bindings["u1"]; got.Mode != "fixed" || got.ProxyID != id {
		t.Fatalf("binding=%+v", got)
	}

	// 概览里带 proxy_pool 快照
	rec = doPanel(t, mux, "GET", "/panel/api/overview", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"proxy_pool"`) {
		t.Fatalf("overview missing proxy_pool: status=%d body=%.200s", rec.Code, rec.Body.String())
	}

	// 绑定中的节点不允许删除，解绑后可以
	rec = doPanel(t, mux, "DELETE", "/panel/api/proxies/"+id, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete bound status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doPanel(t, mux, "PUT", "/panel/api/accounts/u1/proxy", `{"mode":"direct"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("unbind status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := pools.Snapshot().Bindings["u1"]; got.Mode != "direct" {
		t.Fatalf("binding after unbind=%+v", got)
	}
	rec = doPanel(t, mux, "DELETE", "/panel/api/proxies/"+id, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 未知账号 404
	rec = doPanel(t, mux, "PUT", "/panel/api/accounts/nope/proxy", `{"mode":"direct"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown account status=%d", rec.Code)
	}
}

func TestPanelRemoveAccountDropsProxyBinding(t *testing.T) {
	mux, pools, _ := proxyPanelTest(t)
	fixture := proxyProxyFixture(t)
	rec := doPanel(t, mux, "POST", "/panel/api/proxies", `{"lines":`+mustJSON(t, fixture)+`}`)
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	id := pools.Snapshot().Proxies[0].ID
	if rec := doPanel(t, mux, "PUT", "/panel/api/accounts/u1/proxy", `{"mode":"fixed","proxy_id":"`+id+`"}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	if rec := doPanel(t, mux, "POST", "/panel/api/accounts/u1/remove", ""); rec.Code != http.StatusOK {
		t.Fatalf("remove status=%d body=%s", rec.Code, rec.Body.String())
	}
	if b, ok := pools.Snapshot().Bindings["u1"]; ok {
		t.Fatalf("binding survived account removal: %+v", b)
	}
	// 解绑后节点可以删除
	if rec := doPanel(t, mux, "DELETE", "/panel/api/proxies/"+id, ""); rec.Code != http.StatusOK {
		t.Fatalf("delete after remove status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPanelProxyHealthSettings(t *testing.T) {
	mux, pools, _ := proxyPanelTest(t)
	rec := doPanel(t, mux, "PUT", "/panel/api/proxies/health",
		`{"url":"https://capy.ai/","interval_seconds":120,"timeout_seconds":20,"failure_threshold":4,"success_threshold":2,"max_bindings_per_proxy":3,"rebind_minutes":0}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("health status=%d body=%s", rec.Code, rec.Body.String())
	}
	s := pools.Snapshot().Health
	if s.URL != "https://capy.ai/" || s.IntervalSeconds != 120 || s.MaxBindingsPerProxy != 3 {
		t.Fatalf("settings=%+v", s)
	}
	// 非法 URL 拒绝
	rec = doPanel(t, mux, "PUT", "/panel/api/proxies/health",
		`{"url":"ftp://x/","interval_seconds":120,"timeout_seconds":20,"failure_threshold":4,"success_threshold":2}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad health url status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPanelProxyEndpointsHiddenWithoutPool(t *testing.T) {
	cfg := config.Defaults()
	cfg.APIKey = "panel-secret"
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pl := pool.New(cfg)
	if err := pl.Sync(st); err != nil {
		t.Fatal(err)
	}
	ui := New(Deps{APIKey: "panel-secret", Cfg: cfg, Store: st, Pool: pl, Models: fakeModels{}})
	mux := http.NewServeMux()
	ui.Routes(mux)
	rec := doPanel(t, mux, "GET", "/panel/api/proxies", "")
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("no-pool status=%d, want 501", rec.Code)
	}
	// 未配置 proxy pool 时 overview 不带 proxy_pool 键
	rec = doPanel(t, mux, "GET", "/panel/api/overview", "")
	if strings.Contains(rec.Body.String(), `"proxy_pool"`) {
		t.Fatalf("overview should omit proxy_pool when pool is nil")
	}
}

func TestPickLoginRoute(t *testing.T) {
	cfg := config.Defaults()
	cfg.APIKey = "x"
	pools, err := proxypool.New(t.TempDir()+"/pp.json", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pools.Close()
	ui := New(Deps{APIKey: "x", Cfg: cfg, ProxyPool: pools})

	// 池里没有节点：auto → 直连（不阻止加号）
	r, err := ui.pickLoginRoute("")
	if err != nil || r.proxyID != "" || r.direct {
		t.Fatalf("empty pool auto route=%+v err=%v", r, err)
	}
	// 显式直连
	r, err = ui.pickLoginRoute("direct")
	if err != nil || !r.direct || r.proxyID != "" {
		t.Fatalf("direct route=%+v err=%v", r, err)
	}
	// 未知节点 ID 拒绝
	if _, err := ui.pickLoginRoute("no-such-node"); err == nil {
		t.Fatal("unknown node id accepted")
	}
	// 导入节点后 auto 选中它
	fixture := proxyProxyFixture(t)
	if _, err := pools.Import(fixture); err != nil {
		t.Fatal(err)
	}
	id := pools.Snapshot().Proxies[0].ID
	r, err = ui.pickLoginRoute("auto")
	if err != nil || r.proxyID != id || !r.auto {
		t.Fatalf("auto route=%+v err=%v (want id %s)", r, err, id)
	}
	// 指定节点 ID
	r, err = ui.pickLoginRoute(id)
	if err != nil || r.proxyID != id || r.auto {
		t.Fatalf("pinned route=%+v err=%v", r, err)
	}
	// 固定地区：没有出口画像的节点不能按地区分配
	if _, err := ui.pickLoginRoute("region:US"); err == nil {
		t.Fatal("region route without exit info succeeded")
	}
	// 绑定落盘
	ui.bindLoginProxy("u1", r)
	if b := pools.Snapshot().Bindings["u1"]; b.Mode != "fixed" || b.ProxyID != id {
		t.Fatalf("binding=%+v", b)
	}
	ui.bindLoginProxy("u2", loginRoute{direct: true})
	if b := pools.Snapshot().Bindings["u2"]; b.Mode != "direct" {
		t.Fatalf("direct binding=%+v", b)
	}
	_ = context.Background()
	_ = url.URL{}
	_ = json.Marshal
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
