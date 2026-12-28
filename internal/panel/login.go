package panel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/misakano7545/capy2api-panel/internal/capyauth"
	"github.com/misakano7545/capy2api-panel/internal/proxypool"
	"github.com/misakano7545/capy2api-panel/internal/store"
)

// In-flight email-code sign-ins.
//
// The client JWT is held only here, only for the minutes a code is valid, and
// never written to disk: it becomes a stored credential only once Clerk hands
// back a completed session. Restarting the gateway just means starting the
// sign-in again.
const loginTTL = 10 * time.Minute

type pendingLogin struct {
	AttemptID string
	ClientJWT string
	Email     string
	// Route is the exit chosen when the code was requested; the verify step
	// pins the same node and binds the account to it after sign-in.
	Route   loginRoute
	Created time.Time
}

// loginRoute 一次登录（加号）的出站出口。零值 = 直连（未配代理时的默认）。
type loginRoute struct {
	proxyID string
	// auto 表示节点是随机挑的（落盘写 fixed+auto，允许改绑）；手动指定节点为 false。
	auto bool
	// region 非空 = 用户选了「固定地区」：落盘写 region 绑定，节点故障只在本地区内换节点。
	region string
	// direct 表示用户显式选了直连（落盘写 direct 绑定）。
	direct bool
}

// pickLoginRoute 按加号时选的出口挑节点：
//
//	"" / "auto" / "random" → 从启用节点里随机挑一条（无节点则直连）
//	"direct"               → 显式直连
//	"region:<地区键>"       → 同地区绑号最少的可用节点
//	其余                    → 节点 ID（必须存在且启用）
//
// 登录是整条链路里唯一「还没有 uid 可查绑定」的一步，所以必须在这里先钉一个出口；
// 同一批请求前后换 IP 是风控眼里的强关联信号，且事后无法回答「这号从哪条出口登录」。
func (p *Panel) pickLoginRoute(choice string) (loginRoute, error) {
	pool := p.d.ProxyPool
	choice = strings.TrimSpace(choice)
	switch choice {
	case "", "auto", "random":
		if pool == nil {
			return loginRoute{}, nil
		}
		id := pool.PickForLogin()
		if id == "" {
			return loginRoute{}, nil
		}
		return loginRoute{proxyID: id, auto: true}, nil
	case "direct":
		return loginRoute{direct: true}, nil
	}
	if pool == nil {
		return loginRoute{}, errors.New("proxy pool not available")
	}
	if strings.HasPrefix(choice, "region:") {
		region := strings.TrimSpace(strings.TrimPrefix(choice, "region:"))
		if region == "" {
			return loginRoute{}, errors.New("region is required")
		}
		id, err := pool.PickForLoginRegion(region)
		if err != nil {
			return loginRoute{}, err
		}
		return loginRoute{proxyID: id, auto: true, region: region}, nil
	}
	if err := pool.ValidateLoginProxy(choice); err != nil {
		return loginRoute{}, err
	}
	return loginRoute{proxyID: choice}, nil
}

// withRoute 把本次登录的出口钉进 ctx（Clerk 与随后的 /app 调用都走同一条节点）。
func (r loginRoute) withRoute(ctx context.Context) context.Context {
	if r.proxyID == "" {
		return ctx
	}
	return proxypool.WithPinnedProxy(ctx, r.proxyID)
}

// bindLoginProxy 把新号钉在本次登录用的节点上。失败只记日志、不判登录失败：
// 凭据已经落盘，号可用；绑定失败最多让它按默认出口出网，还能在面板里补一次。
func (p *Panel) bindLoginProxy(uid string, r loginRoute) {
	m := p.d.ProxyPool
	if m == nil || uid == "" {
		return
	}
	var err error
	switch {
	case r.proxyID != "" && r.region != "":
		err = m.BindAutoRegionProxy(uid, r.region, r.proxyID)
	case r.proxyID != "" && r.auto:
		err = m.BindAutoProxy(uid, r.proxyID)
	case r.proxyID != "":
		err = m.Bind(uid, proxypool.Binding{Mode: "fixed", ProxyID: r.proxyID})
	case r.direct:
		err = m.Bind(uid, proxypool.Binding{Mode: "direct"})
	}
	if err != nil {
		log.Printf("panel: bind login proxy for %s failed: %v", uid, err)
	}
}

// loginStore is a small TTL map, guarded because two operators (or one operator
// with two tabs) can be mid-sign-in at once.
type loginStore struct {
	mu   sync.Mutex
	m    map[string]*pendingLogin
	used map[string]bool
}

func newLoginStore() *loginStore {
	return &loginStore{m: map[string]*pendingLogin{}, used: map[string]bool{}}
}

func (s *loginStore) put(p *pendingLogin) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	id := randomToken()
	p.Created = time.Now()
	s.m[id] = p
	return id
}

func (s *loginStore) take(id string) (*pendingLogin, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	p, ok := s.m[id]
	if !ok || s.used[id] {
		return nil, false
	}
	return p, true
}

// markUsed keeps the entry until it expires so a double-submit of the same
// login id cannot add the account twice.
func (s *loginStore) markUsed(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.used[id] = true
}

func (s *loginStore) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
	delete(s.used, id)
}

func (s *loginStore) sweepLocked() {
	now := time.Now()
	for id, p := range s.m {
		if now.Sub(p.Created) > loginTTL {
			delete(s.m, id)
			delete(s.used, id)
		}
	}
}

func randomToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return time.Now().Format("20060102150405.000000000")
	}
	return hex.EncodeToString(b)
}

// looksLikeEmail is a cheap shape check: enough to catch typos before an
// upstream round trip, deliberately not an RFC 5322 parser.
func looksLikeEmail(s string) bool {
	at := strings.LastIndex(s, "@")
	if at <= 0 || at == len(s)-1 {
		return false
	}
	domain := s[at+1:]
	return strings.Contains(domain, ".") && !strings.ContainsAny(s, " \t\r\n")
}

// ---- handlers ---------------------------------------------------------------

type loginStartRequest struct {
	Email string `json:"email"`
	// Proxy is the exit choice for this sign-in: ""/"auto" (pick a healthy
	// node), "direct", "region:<key>", or a node id.
	Proxy string `json:"proxy"`
}

// loginStart sends the verification code.
func (p *Panel) loginStart(w http.ResponseWriter, r *http.Request) {
	var req loginStartRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	// Reject obvious bad input here rather than letting Clerk answer 422: the
	// operator gets a clear 400 instead of an upstream error they cannot act on.
	email := strings.TrimSpace(req.Email)
	if !looksLikeEmail(email) {
		fail(w, http.StatusBadRequest, "invalid_email", "请输入有效的邮箱地址")
		return
	}
	req.Email = email
	route, rerr := p.pickLoginRoute(req.Proxy)
	if rerr != nil {
		fail(w, http.StatusBadRequest, "bad_proxy", rerr.Error())
		return
	}
	ctx, cancel := context.WithTimeout(route.withRoute(r.Context()), 45*time.Second)
	defer cancel()

	start, err := p.d.Auth.StartEmailCode(ctx, req.Email)
	if err != nil {
		fail(w, http.StatusBadGateway, "sign_in_failed", err.Error())
		return
	}
	if start.ClientJWT == "" {
		fail(w, http.StatusBadGateway, "no_client_token",
			"Clerk accepted the address but returned no client token in the Authorization header")
		return
	}
	id := p.logins.put(&pendingLogin{
		AttemptID: start.AttemptID,
		ClientJWT: start.ClientJWT,
		Email:     req.Email,
		Route:     route,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"login_id": id,
		"status":   start.Status,
		"factors":  start.SupportedFirstFactors,
		"hint":     "验证码已发送，10 分钟内有效",
		"proxy":    p.routeLabel(route),
	})
}

type loginVerifyRequest struct {
	LoginID string `json:"login_id"`
	Code    string `json:"code"`
}

type loginPasswordRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Proxy    string `json:"proxy"`
}

// routeLabel 出口的可读描述（响应回显与日志用，不含凭据）。
func (p *Panel) routeLabel(r loginRoute) string {
	if r.proxyID == "" {
		return ""
	}
	if p.d.ProxyPool != nil {
		if name := p.d.ProxyPool.NodeLabel(r.proxyID); name != "" {
			return name
		}
	}
	return "proxy"
}

// loginPassword signs in with email + password in one step.
//
// This is the preferred path: most Capy accounts have a password, Clerk
// completes it in a single call, and there is no inbox round trip. The password
// is passed straight through to Clerk and is never written to disk or logged.
func (p *Panel) loginPassword(w http.ResponseWriter, r *http.Request) {
	var req loginPasswordRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	email := strings.TrimSpace(req.Email)
	if !looksLikeEmail(email) {
		fail(w, http.StatusBadRequest, "invalid_email", "请输入有效的邮箱地址")
		return
	}
	if req.Password == "" {
		fail(w, http.StatusBadRequest, "missing_password", "请输入密码")
		return
	}
	route, rerr := p.pickLoginRoute(req.Proxy)
	if rerr != nil {
		fail(w, http.StatusBadRequest, "bad_proxy", rerr.Error())
		return
	}
	ctx, cancel := context.WithTimeout(route.withRoute(r.Context()), deviceEnrollHTTPTimeout)
	defer cancel()

	res, err := p.d.Auth.StartPassword(ctx, email, req.Password)
	if err != nil {
		fail(w, http.StatusBadGateway, "sign_in_failed", err.Error())
		return
	}
	p.finishLogin(w, r, ctx, route, res, email)
}

// finishLogin turns a completed Clerk sign-in into a stored, verified account.
func (p *Panel) finishLogin(w http.ResponseWriter, r *http.Request, ctx context.Context, route loginRoute, res *capyauth.SignInResult, email string) {
	acc, err := p.enrich(ctx, &store.Account{
		UID:       res.UserID,
		SessionID: res.SessionID,
		ClientJWT: res.ClientJWT,
		Enabled:   true,
		Email:     email,
	})
	if err != nil {
		fail(w, http.StatusBadGateway, "verify_failed", err.Error())
		return
	}
	if err := p.d.Store.Save(acc); err != nil {
		fail(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}
	if err := p.d.Pool.Sync(p.d.Store); err != nil {
		fail(w, http.StatusInternalServerError, "reload_failed", err.Error())
		return
	}
	// Bind the account to the exit this sign-in went through, then continue on
	// the account's own uid so later calls follow the binding (a region
	// binding may move within its region).
	p.bindLoginProxy(acc.UID, route)
	ctx = proxypool.WithUID(ctx, acc.UID)
	// Login is considered successful once the account is saved. When the org
	// has no usable device yet, attempt to enroll one automatically; failure
	// becomes a warning instead of failing the sign-in.
	deviceEnrolled, tunnelStarted, warnings := p.autoEnrollOnLogin(ctx, acc)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "uid": acc.UID, "email": acc.Email,
		"org_ids": acc.OrgIDs, "device_id": acc.DeviceID,
		"device_enrolled": deviceEnrolled,
		"tunnel_started":  tunnelStarted,
		"warnings":        warnings,
		"proxy":           p.routeLabel(route),
	})
}

// loginVerify completes the sign-in and adds the account.
func (p *Panel) loginVerify(w http.ResponseWriter, r *http.Request) {
	var req loginVerifyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	pend, ok := p.logins.take(req.LoginID)
	if !ok {
		fail(w, http.StatusNotFound, "login_not_found", "登录会话不存在或已过期，请重新发送验证码")
		return
	}
	ctx, cancel := context.WithTimeout(pend.Route.withRoute(r.Context()), deviceEnrollHTTPTimeout)
	defer cancel()

	res, err := p.d.Auth.AttemptFirstFactor(ctx, pend.AttemptID, pend.ClientJWT, req.Code)
	if err != nil {
		// Keep the pending entry so the operator can retry a mistyped code,
		// unless Clerk says the attempt is finished or unusable.
		if res == nil || res.Status != "complete" {
			fail(w, http.StatusBadGateway, "verify_failed", err.Error())
			return
		}
	}
	p.logins.markUsed(req.LoginID)
	p.logins.forget(req.LoginID)
	p.finishLogin(w, r, ctx, pend.Route, res, pend.Email)
}
