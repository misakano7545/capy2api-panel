package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misakano7545/capy2api-panel/internal/capyauth"
	"github.com/misakano7545/capy2api-panel/internal/config"
	"github.com/misakano7545/capy2api-panel/internal/pool"
	"github.com/misakano7545/capy2api-panel/internal/store"
	"github.com/misakano7545/capy2api-panel/internal/upstream"
)

func TestSessionEvictCallbackOutsideLock(t *testing.T) {
	ss := newSessionStore(time.Minute, 2)

	var mu sync.Mutex
	var evicted []string
	ss.SetOnEvict(func(batch []evictedSession) {
		// Calling Stats() acquires ss.mu; this would deadlock if onEvict were
		// invoked while holding ss.mu.
		_ = ss.Stats()
		mu.Lock()
		for _, ev := range batch {
			evicted = append(evicted, ev.jamID+":"+ev.orgID+":"+ev.uid)
		}
		mu.Unlock()
	})

	// 1. Capacity LRU eviction on put().
	ss.put("k1", &chatSession{jamID: "jam-1", orgID: "org-1", uid: "u1"})
	time.Sleep(5 * time.Millisecond)
	ss.put("k2", &chatSession{jamID: "jam-2", orgID: "org-1", uid: "u1"})
	time.Sleep(5 * time.Millisecond)
	ss.put("k3", &chatSession{jamID: "jam-3", orgID: "org-1", uid: "u1"})

	// 2. Empty jamID must not fire callback.
	ss.put("k4", &chatSession{jamID: "", orgID: "org-1", uid: "u1"})
	// k2 was evicted by k4; now expire k3 and k4 via sweep.
	ss.sweep(time.Now().Add(2 * time.Minute))

	// 3. TTL expiry on get().
	ss.put("k5", &chatSession{jamID: "jam-5", orgID: "org-2", uid: "u2"})
	ss.mu.Lock()
	ss.m["k5"].expiresAt = time.Now().Add(-time.Second)
	ss.mu.Unlock()
	if got := ss.get("k5"); got != nil {
		t.Fatalf("expected expired k5 to return nil, got %+v", got)
	}

	mu.Lock()
	got := append([]string(nil), evicted...)
	mu.Unlock()
	want := []string{
		"jam-1:org-1:u1",
		"jam-2:org-1:u1",
		"jam-3:org-1:u1",
		"jam-5:org-2:u2",
	}
	if len(got) != len(want) {
		t.Fatalf("evicted = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("evicted[%d] = %q, want %q (all=%v)", i, got[i], want[i], got)
		}
	}
}

func newTestPoolWithAccount(t *testing.T, cfg *config.Config, acc *store.Account) *pool.Pool {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if acc != nil {
		if err := st.Save(acc); err != nil {
			t.Fatalf("store.Save: %v", err)
		}
	}
	p := pool.New(cfg)
	if err := p.Sync(st); err != nil {
		t.Fatalf("pool.Sync: %v", err)
	}
	return p
}

func TestJamCleanupInterruptThenDelete(t *testing.T) {
	t.Setenv("CAPY2API_DELETE_EVICTED_JAMS", "")

	var mu sync.Mutex
	var calls []string
	var deletedIDs []string
	done := make(chan struct{}, 1)

	clerkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"token","jwt":"sess-jwt-1"}`)
	}))
	defer clerkSrv.Close()

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/app/orgs/org_1/jams/delete" {
			var body struct {
				JamIDs []string `json:"jamIds"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			deletedIDs = append(deletedIDs, body.JamIDs...)
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/app/orgs/org_1/jams/delete" {
			_, _ = io.WriteString(w, `{"outcomes":[{"jamId":"jam_old","outcome":"deleted"}]}`)
			select {
			case done <- struct{}{}:
			default:
			}
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer apiSrv.Close()

	cfg := config.Defaults()
	cfg.API.Base = apiSrv.URL
	cfg.Clerk.FrontendAPI = clerkSrv.URL
	cfg.Upstream.HeaderTimeout = 0
	cfg.Pool.SessionMax = 1
	cfg.Pool.SessionPersist = false

	p := newTestPoolWithAccount(t, cfg, &store.Account{
		UID:       "user_1",
		SessionID: "sess_1",
		ClientJWT: "client_jwt_1",
		OrgIDs:    []string{"org_1"},
		Enabled:   true,
	})
	auth := capyauth.NewManager(cfg)
	client := upstream.NewClient(cfg)

	srv := New(cfg, p, auth, client)
	srv.sess.put("k1", &chatSession{jamID: "jam_old", orgID: "org_1", uid: "user_1"})
	// Second put triggers LRU eviction of k1 -> async Interrupt then DeleteJams.
	srv.sess.put("k2", &chatSession{jamID: "jam_new", orgID: "org_1", uid: "user_1"})

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for evicted jam cleanup")
	}

	mu.Lock()
	gotCalls := append([]string(nil), calls...)
	gotDeleted := append([]string(nil), deletedIDs...)
	mu.Unlock()

	wantCalls := []string{
		"POST /app/orgs/org_1/jams/jam_old/interrupt",
		"POST /app/orgs/org_1/jams/delete",
	}
	if len(gotCalls) != len(wantCalls) || gotCalls[0] != wantCalls[0] || gotCalls[1] != wantCalls[1] {
		t.Fatalf("calls = %v, want %v", gotCalls, wantCalls)
	}
	if len(gotDeleted) != 1 || gotDeleted[0] != "jam_old" {
		t.Fatalf("deleted jamIds = %v, want [jam_old]", gotDeleted)
	}
}

func TestJamCleanupNoOpWhenDisabledOrMissingAccount(t *testing.T) {
	var hits atomic.Int32
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer apiSrv.Close()

	cfg := config.Defaults()
	cfg.API.Base = apiSrv.URL
	cfg.Clerk.FrontendAPI = apiSrv.URL
	cfg.Upstream.HeaderTimeout = 0
	cfg.Pool.SessionMax = 1
	cfg.Pool.SessionPersist = false

	p := newTestPoolWithAccount(t, cfg, &store.Account{
		UID:       "user_1",
		SessionID: "sess_1",
		ClientJWT: "client_jwt_1",
		OrgIDs:    []string{"org_1"},
		Enabled:   true,
	})
	auth := capyauth.NewManager(cfg)
	client := upstream.NewClient(cfg)

	// 1. Disabled via env var.
	t.Setenv("CAPY2API_DELETE_EVICTED_JAMS", "0")
	srv := New(cfg, p, auth, client)
	srv.scheduleJamCleanup([]evictedSession{{"jam_1", "org_1", "user_1"}})
	srv.cleanupWG.Wait()

	// 2. Enabled, but account missing from pool.
	t.Setenv("CAPY2API_DELETE_EVICTED_JAMS", "1")
	srv.scheduleJamCleanup([]evictedSession{{"jam_1", "org_1", "user_missing"}})
	srv.cleanupWG.Wait()

	// 3. Nil upstream client must not panic when session evicts.
	srvNil := New(cfg, p, auth, nil)
	srvNil.sess.put("a", &chatSession{jamID: "jam_a", orgID: "org_1", uid: "user_1"})
	srvNil.sess.put("b", &chatSession{jamID: "jam_b", orgID: "org_1", uid: "user_1"})

	if hits.Load() != 0 {
		t.Fatalf("expected 0 upstream hits, got %d", hits.Load())
	}
}

func TestJamPinsDeferRetirementUntilLastRelease(t *testing.T) {
	for _, mode := range []string{"capacity", "expiry"} {
		t.Run(mode, func(t *testing.T) {
			ss := newSessionStore(time.Hour, 1)
			var retired []evictedSession
			ss.SetOnEvict(func(b []evictedSession) { retired = append(retired, b...) })
			ss.put("key", &chatSession{jamID: "old", orgID: "org", uid: "u"})
			_, r1 := ss.lookup("key", true)
			_, r2 := ss.lookup("key", true)
			if r1 == nil || r2 == nil {
				t.Fatal("missing pins")
			}
			if mode == "capacity" {
				ss.put("other", &chatSession{})
			} else {
				ss.sweep(time.Now().Add(2 * time.Hour))
			}
			if len(retired) != 0 {
				t.Fatalf("retired while held: %v", retired)
			}
			ss.put("key", &chatSession{jamID: "new", orgID: "org", uid: "u"})
			r2()
			if len(retired) != 0 {
				t.Fatalf("early retirement: %v", retired)
			}
			r1()
			if !reflect.DeepEqual(retired, []evictedSession{{"old", "org", "u"}}) {
				t.Fatalf("retired %v", retired)
			}
			if n := len(ss.inUse); n != 0 {
				t.Fatalf("%d leaked pins", n)
			}
		})
	}
}

func TestSweepBatchesCleanupByOwnerAndOrg(t *testing.T) {
	t.Setenv("CAPY2API_DELETE_EVICTED_JAMS", "1")
	cfg := config.Defaults()
	cfg.Pool.SessionPersist = false
	var jwtCalls atomic.Int32
	authHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwtCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"token","jwt":"test"}`)
	}))
	defer authHost.Close()
	var mu sync.Mutex
	var deletes []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/delete") {
			var v struct {
				IDs []string `json:"jamIds"`
			}
			if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
				t.Error(err)
			}
			sort.Strings(v.IDs)
			mu.Lock()
			deletes = append(deletes, r.URL.Path+":"+strings.Join(v.IDs, ","))
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	}))
	defer api.Close()
	cfg.API.Base = api.URL
	cfg.Clerk.FrontendAPI = authHost.URL
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{"a", "b"} {
		if err := st.Save(&store.Account{UID: uid, SessionID: "session" + uid, ClientJWT: "test", Enabled: true, OrgIDs: []string{"org"}}); err != nil {
			t.Fatal(err)
		}
	}
	p := pool.New(cfg)
	if err := p.Sync(st); err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, p, capyauth.NewManager(cfg), upstream.NewClient(cfg))
	for _, id := range []evictedSession{{"one", "org", "a"}, {"two", "", "a"}, {"three", "other", "a"}, {"four", "org", "b"}} {
		srv.sess.put(id.jamID, &chatSession{jamID: id.jamID, orgID: id.orgID, uid: id.uid})
	}
	srv.sess.sweep(time.Now().Add(365 * 24 * time.Hour))
	srv.cleanupWG.Wait()
	mu.Lock()
	defer mu.Unlock()
	sort.Strings(deletes)
	want := []string{"/app/orgs/org/jams/delete:four", "/app/orgs/org/jams/delete:one,two", "/app/orgs/other/jams/delete:three"}
	if !reflect.DeepEqual(deletes, want) {
		t.Fatalf("deletes %v want %v", deletes, want)
	}
	// SessionJWT may serve the second org for "a" from its per-UID cache.
	if n := jwtCalls.Load(); n < 2 || n > 3 {
		t.Fatalf("JWT exchanges %d", n)
	}
}

func TestJamCleanupShutdownBoundedAndIdempotent(t *testing.T) {
	cfg := config.Defaults()
	cfg.Pool.SessionPersist = false
	srv := New(cfg, nil, nil, nil)
	srv.cleanupWG.Add(1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := srv.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown = %v", err)
	}
	if srv.cleanupCtx.Err() != context.Canceled {
		t.Fatal("worker context not canceled")
	}
	srv.cleanupWG.Done()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	if err := srv.Shutdown(ctx2); err != nil {
		t.Fatal(err)
	}
}

func TestPoolAccountSnapshotOwnsOrgIDs(t *testing.T) {
	p := newTestPoolWithAccount(t, config.Defaults(), &store.Account{UID: "u", OrgIDs: []string{"org"}})
	a, ok := p.Account("u")
	if !ok {
		t.Fatal("missing account")
	}
	a.OrgIDs[0] = "changed"
	b, ok := p.Account("u")
	if !ok || b.DefaultOrg() != "org" {
		t.Fatalf("snapshot aliases stored account")
	}
	if _, ok := p.Account("missing"); ok {
		t.Fatal("missing account found")
	}
}

func TestJamShutdownCancelsWorkerAndClosesAdmission(t *testing.T) {
	t.Setenv("CAPY2API_DELETE_EVICTED_JAMS", "1")
	cfg := config.Defaults()
	cfg.Pool.SessionPersist = false
	started, stopped, finish := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var hits atomic.Int32
	authHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if hits.Add(1) != 1 {
			t.Error("unexpected second JWT exchange")
			return
		}
		close(started)
		select {
		case <-r.Context().Done():
		case <-finish:
		}
		close(stopped)
	}))
	defer authHost.Close()
	defer close(finish)
	cfg.Clerk.FrontendAPI = authHost.URL
	cfg.API.Base = authHost.URL
	p := newTestPoolWithAccount(t, cfg, &store.Account{UID: "u", SessionID: "s", ClientJWT: "c", OrgIDs: []string{"org"}})
	srv := New(cfg, p, capyauth.NewManager(cfg), upstream.NewClient(cfg))
	batch := []evictedSession{{"jam", "org", "u"}}
	srv.scheduleJamCleanup(batch)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("JWT exchange did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("upstream exchange did not see cancellation")
	}
	srv.scheduleJamCleanup(batch)
	srv.cleanupWG.Wait()
	if hits.Load() != 1 {
		t.Fatalf("unexpected JWT exchanges: %d", hits.Load())
	}
}

func TestSharedJamRetiredOnlyAfterLastBinding(t *testing.T) {
	ss := newSessionStore(time.Hour, 2)
	var retired []evictedSession
	ss.SetOnEvict(func(v []evictedSession) { retired = append(retired, v...) })
	for _, key := range []string{"original", "alias"} {
		ss.put(key, &chatSession{jamID: "shared", orgID: "org", uid: "u"})
	}
	_, release := ss.lookup("original", true)
	ss.mu.Lock()
	ss.m["original"].expiresAt = time.Now().Add(-time.Minute)
	ss.mu.Unlock()
	ss.get("original")
	release()
	if len(retired) != 0 {
		t.Fatalf("retired live alias: %v", retired)
	}
	ss.sweep(time.Now().Add(2 * time.Hour))
	if !reflect.DeepEqual(retired, []evictedSession{{"shared", "org", "u"}}) {
		t.Fatalf("retired %v", retired)
	}
}
