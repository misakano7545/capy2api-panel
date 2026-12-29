// Command server runs the capy2api gateway: an OpenAI-compatible API in front
// of a pool of Capy desktop accounts.
package main

import (
	"context"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/misakano7545/capy2api-panel/internal/capyauth"
	"github.com/misakano7545/capy2api-panel/internal/config"
	"github.com/misakano7545/capy2api-panel/internal/devicetunnel"
	"github.com/misakano7545/capy2api-panel/internal/netutil"
	"github.com/misakano7545/capy2api-panel/internal/panel"
	"github.com/misakano7545/capy2api-panel/internal/pool"
	"github.com/misakano7545/capy2api-panel/internal/proxypool"
	"github.com/misakano7545/capy2api-panel/internal/reqlog"
	"github.com/misakano7545/capy2api-panel/internal/server"
	"github.com/misakano7545/capy2api-panel/internal/store"
	"github.com/misakano7545/capy2api-panel/internal/upstream"
)

var appVersion = "0.1.0"

func main() {
	configPath := flag.String("config", "config.json", "path to config.json")
	flag.Parse()

	cfg, generated, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	_ = generated

	// Mirror the standard logger into an in-memory ring so the panel can show
	// recent activity without shelling into the host. stderr stays attached:
	// journald is still the durable record.
	logRing := panel.NewRing(1000)
	log.SetOutput(io.MultiWriter(os.Stderr, logRing))

	// Per-request metrics are always on; the JSONL archive is opt-in.
	reqLog := reqlog.New(reqlog.Config{
		Dir:           filepath.Join(cfg.DataDir, "logs"),
		Enabled:       cfg.Log.Archive,
		RetentionDays: cfg.Log.RetentionDays,
		MaxBytes:      int64(cfg.Log.MaxMB) << 20,
	})
	defer reqLog.Close()

	st, err := store.Open(cfg.AuthDir)
	if err != nil {
		log.Fatalf("open auth dir: %v", err)
	}

	p := pool.New(cfg)
	if err := p.Sync(st); err != nil {
		log.Fatalf("sync pool: %v", err)
	}

	authMgr := capyauth.NewManager(cfg)
	client := upstream.NewClient(cfg)
	srv := server.New(cfg, p, authMgr, client)
	srv.SetRequestLog(reqLog)

	// Operator proxy pool: state lives in <data_dir>/proxy-pool.json. Every
	// account's outbound traffic (business API, public SSE, realtime socket,
	// device tunnel, Clerk token exchange) follows that account's binding.
	proxies, err := proxypool.New(filepath.Join(cfg.DataDir, "proxy-pool.json"),
		netutil.NewTransport(cfg.Upstream.HeaderTimeout.Std()),
		&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second})
	if err != nil {
		log.Fatalf("proxy pool: %v", err)
	}
	defer proxies.Close()
	proxies.SetExitLookup(cfg.Proxy.ExitLookup)
	client.SetProxyPool(proxies)
	authMgr.SetProxyPool(proxies)
	srv.SetProxyPool(proxies)

	// Hold a device tunnel per account that has one, so Capy considers those
	// devices online and will run threads on them. Tunnel connectivity is fed
	// into the pool so an offline device leaves rotation immediately and a
	// reconnect puts it back without waiting for a breaker to expire.
	tunnels := devicetunnel.NewManager(cfg)
	tunnels.SetProxyPool(proxies)
	tunnels.SetOnChange(func(uid string, online bool) {
		p.SetDeviceOnline(uid, online)
	})
	srv.SetTunnels(tunnels)
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()
	go proxies.Run(rootCtx)
	accounts, _ := st.List()
	tunnels.Start(rootCtx, accounts)
	defer tunnels.Stop()
	if cfg.DeviceTunnel.Enabled {
		log.Printf("device tunnel: enabled (allow_bash=%v, worktree_base=%s, worktree_ttl=%s, worktree_max_mb=%d)",
			cfg.DeviceTunnel.AllowBash, cfg.DeviceTunnel.WorktreeBase,
			cfg.DeviceTunnel.WorktreeTTL.Std(), cfg.DeviceTunnel.WorktreeMaxMB)
	}
	srv.Start(rootCtx)

	// The panel writes config back to the path we loaded it from, so a policy
	// change survives a restart. With -config="" that pointer is nil and the
	// panel serves config read-only rather than pretending to save.
	abs, _ := filepath.Abs(*configPath)
	var saveCfg func(*config.Config) error
	if *configPath != "" {
		saveCfg = func(c *config.Config) error { return c.Save(abs) }
	}
	panelUI := panel.New(panel.Deps{
		Tunnels:     tunnels,
		Logs:        logRing,
		RequestLog:  reqLog,
		APIKey:      cfg.APIKey,
		Keys:        srv,
		Status:      srv,
		Models:      srv,
		Store:       st,
		Pool:        p,
		Auth:        authMgr,
		Client:      client,
		Cfg:         cfg,
		ConfigPath:  abs,
		SaveConfig:  saveCfg,
		ClientCache: srv,
		Version:     appVersion,
		ProxyPool:   proxies,
	})

	mux := http.NewServeMux()
	srv.Routes(mux)
	panelUI.Routes(mux)

	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           mux,
		ReadHeaderTimeout: 30 * time.Second,
		ReadTimeout:       cfg.Server.ReadTimeout.Std(),
		IdleTimeout:       120 * time.Second,
		// No global WriteTimeout: long SSE streams would be killed.
	}

	log.Printf("capy2api %s listening on %s (config=%s, auths=%s, accounts=%d)",
		appVersion, cfg.Listen, abs, cfg.AuthDir, p.Count())

	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	log.Printf("shutting down")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(ctx); err != nil {
		log.Printf("http shutdown: %v", err)
	}
	rootCancel()
	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cleanupCancel()
	if err := srv.Shutdown(cleanupCtx); err != nil {
		log.Printf("jam cleanup shutdown: %v", err)
	}
}
