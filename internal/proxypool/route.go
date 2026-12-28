package proxypool

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
)

// route.go 把号池的出口选择接到普通 http.Client 上（capy2api 适配层）。
//
// 业务侧不需要逐个改调用点去调 Do：用一个包装过的 http.Client 发请求即可，
// 出口按请求上下文决定（优先级从高到低）：
//
//  1. ctx 里钉住的节点（WithPinnedProxy）——登录/绑定这类还没有 uid 的出站；
//  2. ctx 里的账号 uid（WithUID）——号池调用方手里有账号对象时直接带上；
//  3. 请求头里的 Clerk 会话 JWT（Authorization: Bearer <jwt>）的 sub 声明——
//     capy2api 的业务 API 每个请求都带它，sub 就是账号 uid（user_…），
//     因此即使某个调用点忘了带 ctx，也能按账号选路；
//  4. 以上都没有 → 原样直连（未配代理的部署行为不变）。
//
// 选定节点之后的一切（错误归类、空闲连接清理、407 判定、按账号隔离连接池）与
// Do 走同一套实现，不另起一套。

type ctxKey int

const (
	uidKey ctxKey = iota + 1
	pinKey
)

// WithUID 把账号 uid 写进 ctx：该 ctx 上的出站按这个账号的绑定选出口。
func WithUID(ctx context.Context, uid string) context.Context {
	if ctx == nil || strings.TrimSpace(uid) == "" {
		return ctx
	}
	return context.WithValue(ctx, uidKey, uid)
}

// UIDFrom 取 ctx 里的账号 uid；没有则为空。
func UIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(uidKey).(string)
	return s
}

// WithPinnedProxy 把出站钉在指定节点上（登录等还没有账号的场景）。
func WithPinnedProxy(ctx context.Context, id string) context.Context {
	if ctx == nil || strings.TrimSpace(id) == "" {
		return ctx
	}
	return context.WithValue(ctx, pinKey, id)
}

// PinnedProxy 取 ctx 里钉住的节点 ID；没有则为空。
func PinnedProxy(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(pinKey).(string)
	return s
}

// routeUID 解析一次请求的选路身份：ctx 优先，其次 Authorization 里 Clerk
// 会话 JWT 的 sub 声明。
func routeUID(ctx context.Context, h http.Header) string {
	if uid := UIDFrom(ctx); uid != "" {
		return uid
	}
	auth := h.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(auth, prefix) {
		return ""
	}
	return JWTSubject(auth[len(prefix):])
}

// JWTSubject 读取会话 JWT 的 sub 声明（不验签：只用来选路，不用于鉴权）。
// 不是三段式 JWT、解码失败或 sub 不像账号 uid（user_ 前缀）时返回空。
func JWTSubject(tok string) string {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return ""
	}
	var claims struct {
		Sub string `json:"sub"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	if !strings.HasPrefix(claims.Sub, "user_") {
		return ""
	}
	return claims.Sub
}

// routeTransport 按请求上下文把请求送进号池；没有路由时回落 base 直连。
type routeTransport struct {
	m    *Manager
	base http.RoundTripper
}

func (rt *routeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	// uid 优先于钉住的节点：登录完成、账号落盘后 ctx 里还带着当时的 pin，
	// 但此后应当按账号自己的绑定出网（地区绑定可在本地区内换节点）。
	if uid := routeUID(ctx, req.Header); uid != "" {
		n, proxied, tr, err := rt.m.route(ctx, uid, "", uid)
		if err != nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, err
		}
		if !proxied {
			return rt.base.RoundTrip(req)
		}
		return doViaTransport(req, n, tr)
	}
	if pin := PinnedProxy(ctx); pin != "" {
		n, tr, err := rt.m.pinnedTransport(pin)
		if err != nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, err
		}
		return doViaTransport(req, n, tr)
	}
	return rt.base.RoundTrip(req)
}

// WrapClient 返回 base 的浅拷贝，其 Transport 按请求上下文经号池出站。
// m 为 nil 时原样返回 base（未配代理池的调用方与测试不受影响）。
func (m *Manager) WrapClient(base *http.Client) *http.Client {
	if m == nil || base == nil {
		return base
	}
	if _, already := base.Transport.(*routeTransport); already {
		return base
	}
	baseRT := base.Transport
	if baseRT == nil {
		baseRT = http.DefaultTransport
	}
	cp := *base
	cp.Transport = &routeTransport{m: m, base: baseRT}
	return &cp
}
