package panel

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/misakano7545/capy2api-panel/internal/proxypool"
)

// 代理池面板接口（从 workbuddy2api-panel 的 internal/panel/proxies.go 移植）。
//
// capy2api 只有一个上游域（没有 wb 的 cn/global 双 realm），所以这里不提供
// realm 默认出口那一组路由；账号绑定（随机 / 直连 / 指定节点 / 固定地区）与
// 健康检测、订阅导入、WARP 注册全部保留。

func (p *Panel) proxySnapshot() any {
	if p.d.ProxyPool == nil {
		return nil
	}
	return p.d.ProxyPool.Snapshot()
}

func (p *Panel) proxyRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /panel/api/proxies", p.guard(p.proxies))
	mux.HandleFunc("POST /panel/api/proxies", p.guard(p.proxyImport))
	mux.HandleFunc("POST /panel/api/proxies/warp", p.guard(p.proxyAddWarp))
	mux.HandleFunc("PATCH /panel/api/proxies/{id}", p.guard(p.proxyUpdate))
	mux.HandleFunc("DELETE /panel/api/proxies/{id}", p.guard(p.proxyDelete))
	mux.HandleFunc("POST /panel/api/proxies/check", p.guard(p.proxyCheck))
	mux.HandleFunc("POST /panel/api/proxies/{id}/check", p.guard(p.proxyCheck))
	mux.HandleFunc("PUT /panel/api/proxies/health", p.guard(p.proxyHealth))
	mux.HandleFunc("PUT /panel/api/accounts/{uid}/proxy", p.guard(p.accountProxy))
}

func (p *Panel) proxyReady(w http.ResponseWriter) bool {
	if p.d.ProxyPool == nil {
		fail(w, http.StatusNotImplemented, "proxy_unavailable", "proxy pool is not configured")
		return false
	}
	return true
}

func proxyBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return false
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		fail(w, http.StatusBadRequest, "bad_json", "request body must contain one JSON value")
		return false
	}
	return true
}

func proxyError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, proxypool.ErrNotFound) {
		status = http.StatusNotFound
	} else if errors.Is(err, proxypool.ErrBound) {
		status = http.StatusConflict
	}
	fail(w, status, "proxy_error", err.Error())
}

func (p *Panel) proxies(w http.ResponseWriter, r *http.Request) {
	if p.proxyReady(w) {
		writeJSON(w, http.StatusOK, p.proxySnapshot())
	}
}

func (p *Panel) proxyImport(w http.ResponseWriter, r *http.Request) {
	if !p.proxyReady(w) {
		return
	}
	var body struct {
		Lines string `json:"lines"`
	}
	if !proxyBody(w, r, &body) {
		return
	}
	results, err := p.d.ProxyPool.Import(body.Lines)
	if err != nil {
		proxyError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "results": results})
}

// proxyAddWarp 注册一个 Cloudflare WARP 匿名设备并加进代理池（见 proxypool/warp.go）。
func (p *Panel) proxyAddWarp(w http.ResponseWriter, r *http.Request) {
	if !p.proxyReady(w) {
		return
	}
	id, err := p.d.ProxyPool.AddWarp(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, "warp_failed", "register WARP failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (p *Panel) proxyUpdate(w http.ResponseWriter, r *http.Request) {
	if !p.proxyReady(w) {
		return
	}
	var body proxypool.Input
	if !proxyBody(w, r, &body) {
		return
	}
	if err := p.d.ProxyPool.Update(r.PathValue("id"), body); err != nil {
		proxyError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (p *Panel) proxyDelete(w http.ResponseWriter, r *http.Request) {
	if !p.proxyReady(w) {
		return
	}
	if err := p.d.ProxyPool.Delete(r.PathValue("id")); err != nil {
		proxyError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (p *Panel) proxyCheck(w http.ResponseWriter, r *http.Request) {
	if !p.proxyReady(w) {
		return
	}
	if err := p.d.ProxyPool.RequestCheck(r.PathValue("id")); err != nil {
		proxyError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "queued": true})
}

func (p *Panel) proxyHealth(w http.ResponseWriter, r *http.Request) {
	if !p.proxyReady(w) {
		return
	}
	var body proxypool.Settings
	if !proxyBody(w, r, &body) {
		return
	}
	if err := p.d.ProxyPool.Configure(body); err != nil {
		proxyError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (p *Panel) accountProxy(w http.ResponseWriter, r *http.Request) {
	if !p.proxyReady(w) {
		return
	}
	p.proxyAccountMu.Lock()
	defer p.proxyAccountMu.Unlock()
	uid := r.PathValue("uid")
	if _, err := p.d.Store.Get(uid); err != nil {
		fail(w, http.StatusNotFound, "not_found", "no such account")
		return
	}
	var body proxypool.Binding
	if !proxyBody(w, r, &body) {
		return
	}
	if body.Mode == "region" {
		id, err := p.d.ProxyPool.BindAutoByRegion(uid, body.Region)
		if err != nil {
			proxyError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "proxy_id": id})
		return
	}
	if err := p.d.ProxyPool.Bind(uid, body); err != nil {
		proxyError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
