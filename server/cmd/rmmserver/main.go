// rmmserver is the control-plane binary. All logical roles (api,
// gateway, worker) live in this one binary and are enabled with
// --roles; at small scale run all of them in one process, at large
// scale run dedicated pools per role behind the same image.
//
// Subcommands:
//
//	rmmserver [--roles=...] [--listen=...]   serve (default)
//	rmmserver bootstrap --tenant NAME --slug SLUG --email EMAIL
//	    creates the first tenant + owner; password read from
//	    RMM_BOOTSTRAP_PASSWORD. Uses the owner connection
//	    (RMM_DATABASE_URL), since RLS blocks tenant creation otherwise.
//	rmmserver fix-migration-history   (run by the container entrypoint)
//	rmmserver provision-app-role      (run by the container entrypoint)
//	    lets RMM_APP_ROLE log in with RMM_APP_DB_PASSWORD (see dbrole.go)
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/codex666-cenotaph/rmmagic/server/internal/api"
	"github.com/codex666-cenotaph/rmmagic/server/internal/bootstrap"
	"github.com/codex666-cenotaph/rmmagic/server/internal/clientip"
	"github.com/codex666-cenotaph/rmmagic/server/internal/gateway"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/storage"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
	"github.com/codex666-cenotaph/rmmagic/shared/version"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)

	if len(os.Args) > 1 && os.Args[1] == "fix-migration-history" {
		runFixMigrationHistory(log)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "provision-app-role" {
		runProvisionAppRole(log)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "bootstrap" {
		runBootstrap(log, os.Args[2:])
		return
	}
	runServe(log)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// openOwnerStore opens the privileged owner connection (RMM_DATABASE_URL)
// for administrative subcommands. The server itself uses openAppStore.
func openOwnerStore(ctx context.Context, log *slog.Logger) *store.Store {
	dsn := os.Getenv("RMM_DATABASE_URL")
	if dsn == "" {
		log.Error("RMM_DATABASE_URL is required")
		os.Exit(2)
	}
	st, err := store.Open(ctx, dsn, "")
	if err != nil {
		log.Error("database connection failed", "error", err)
		os.Exit(1)
	}
	return st
}

func runBootstrap(log *slog.Logger, args []string) {
	fs := flag.NewFlagSet("bootstrap", flag.ExitOnError)
	tenant := fs.String("tenant", "", "tenant (MSP) display name")
	slug := fs.String("slug", "", "tenant slug")
	email := fs.String("email", "", "owner email")
	_ = fs.Parse(args)

	password := os.Getenv("RMM_BOOTSTRAP_PASSWORD")
	if password == "" {
		log.Error("set RMM_BOOTSTRAP_PASSWORD (not a flag, to keep it out of shell history args)")
		os.Exit(2)
	}

	ctx := context.Background()
	// Owner connection, so tenant creation passes RLS.
	st := openOwnerStore(ctx, log)
	defer st.Close()

	id, err := bootstrap.Run(ctx, st, bootstrap.Input{
		TenantName: *tenant, Slug: *slug, Email: *email, Password: password,
	})
	if err != nil {
		log.Error("bootstrap failed", "error", err)
		os.Exit(1)
	}
	log.Info("tenant bootstrapped", "tenant_id", id.String(), "owner", *email)
}

// openBlobs builds the release blob store. Defaults to a filesystem backend
// (RMM_STORAGE_DIR); set RMM_S3_ENDPOINT/RMM_S3_BUCKET to use S3/MinIO.
func openBlobs(log *slog.Logger) storage.Store {
	if ep := os.Getenv("RMM_S3_ENDPOINT"); ep != "" {
		s3, err := storage.NewS3(storage.S3Config{
			Endpoint:  ep,
			Bucket:    os.Getenv("RMM_S3_BUCKET"),
			AccessKey: os.Getenv("RMM_S3_ACCESS_KEY"),
			SecretKey: os.Getenv("RMM_S3_SECRET_KEY"),
			UseSSL:    envOr("RMM_S3_USE_SSL", "true") != "false",
		})
		if err != nil {
			log.Error("S3 storage init failed", "error", err)
			os.Exit(2)
		}
		log.Info("release storage: s3", "endpoint", ep, "bucket", os.Getenv("RMM_S3_BUCKET"))
		return s3
	}
	dir := envOr("RMM_STORAGE_DIR", "/var/lib/rmmserver/releases")
	fsStore, err := storage.NewFS(dir)
	if err != nil {
		log.Error("filesystem storage init failed", "dir", dir, "error", err)
		os.Exit(2)
	}
	log.Info("release storage: filesystem", "dir", dir)
	return fsStore
}

func runServe(log *slog.Logger) {
	var listenAddr string
	roles := flag.String("roles", "api,gateway,worker", "comma-separated roles to run: api,gateway,worker")
	webDir := flag.String("web-dir", envOr("RMM_WEB_DIR", ""), "directory of built web assets to serve (empty = no UI)")
	flag.StringVar(&listenAddr, "listen", envOr("RMM_LISTEN", ":8080"), "HTTP listen address")
	flag.Parse()

	enabled := map[string]bool{}
	for _, r := range strings.Split(*roles, ",") {
		switch r = strings.TrimSpace(r); r {
		case "api", "gateway", "worker":
			enabled[r] = true
		case "":
		default:
			log.Error("unknown role", "role", r)
			os.Exit(2)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"version":%q,"commit":%q,"protocol":%d}`,
			version.Version, version.Commit, version.ProtocolVersion)
	})

	if enabled["api"] || enabled["gateway"] || enabled["worker"] {
		st := openAppStore(ctx, log)
		defer st.Close()

		// The master key: required by the API; optional for the gateway and
		// worker roles, which use it to drive CloudManager migrations and
		// backups (and webhook signing) when it is present.
		var box *secrets.Box
		if k := os.Getenv("RMM_MASTER_KEY"); k != "" || enabled["api"] {
			var err error
			box, err = secrets.NewBox(k)
			if err != nil {
				log.Error("RMM_MASTER_KEY invalid", "error", err)
				os.Exit(2)
			}
		}

		// Reverse proxies (the bundled nginx) whose X-Forwarded-For /
		// X-Real-IP headers are believed. Empty: none, the direct peer is
		// the client.
		trusted, err := clientip.ParseTrusted(os.Getenv("RMM_TRUSTED_PROXIES"))
		if err != nil {
			log.Error("RMM_TRUSTED_PROXIES invalid", "error", err)
			os.Exit(2)
		}
		ips := clientip.New(trusted)
		if len(trusted) > 0 {
			log.Info("trusting forwarding headers from proxies", "prefixes", fmt.Sprint(trusted))
		}

		var gw *gateway.Gateway
		var blobs storage.Store
		if enabled["gateway"] {
			gw = gateway.New(st, log)
			gw.Box = box
			gw.ClientIP = ips
			mux.HandleFunc("GET /agent/v1/connect", gw.HandleConnect)
		}
		if enabled["api"] {
			cookieSecure := envOr("RMM_COOKIE_SECURE", "true") != "false"
			srv := api.NewServer(st, box, log, cookieSecure)
			// Origins allowed to make cookie-authenticated state-changing
			// requests besides the request's own (CSRF defence; set it to
			// the dashboard URL users open, comma-separated if several).
			origins, err := api.ParseAllowedOrigins(os.Getenv("RMM_PUBLIC_URL"))
			if err != nil {
				log.Error("RMM_PUBLIC_URL invalid", "error", err)
				os.Exit(2)
			}
			srv.AllowedOrigins = origins
			srv.Gateway = gw
			srv.ClientIP = ips
			blobs = openBlobs(log)
			srv.Blobs = blobs
			// How often agents re-run software discovery (Docker,
			// Kubernetes, ...). Go duration, e.g. "6h", "30m".
			if v := os.Getenv("RMM_DISCOVERY_INTERVAL"); v != "" {
				d, err := time.ParseDuration(v)
				if err != nil {
					log.Error("RMM_DISCOVERY_INTERVAL invalid", "value", v, "error", err)
					os.Exit(2)
				}
				srv.DiscoveryInterval = api.ClampDiscoveryInterval(d)
				log.Info("software discovery interval", "interval", srv.DiscoveryInterval.String())
			}
			// Optional in-dashboard AI assistant. Enabled only when an
			// Anthropic API key is configured; otherwise the endpoint 503s.
			if key := os.Getenv("RMM_ANTHROPIC_API_KEY"); key != "" {
				srv.Assistant = api.NewAssistant(key, os.Getenv("RMM_ASSISTANT_MODEL"))
				log.Info("AI assistant enabled")
			}
			mux.Handle("/api/v1/", srv.Handler())
			mux.Handle("/agent/v1/enroll", srv.Handler())
			mux.Handle("/agent/v1/stats", srv.Handler())
			mux.Handle("/agent/v1/inventory", srv.Handler())
			mux.Handle("/agent/v1/discovery", srv.Handler())
			mux.Handle("/agent/v1/monitors", srv.Handler())
			// Monitoring packs, agent phase: signed bundle, results.
			mux.Handle("/agent/v1/packs", srv.Handler())
			mux.Handle("/agent/v1/pack-results", srv.Handler())
			// Subtree mount so the {id} download route reaches the API mux.
			mux.Handle("/agent/v1/releases/", srv.Handler())
			// Hardware collectors (rmmcollector): enroll, targets, snapshots.
			mux.Handle("/collector/v1/", srv.Handler())
			// Public installer downloads (latest agent binary per os/arch).
			mux.Handle("/releases/", srv.Handler())
			// Register the agent binaries compiled into this image (signed
			// with RMM_UPDATE_SIGNING_KEY) so every deploy ships its agent.
			srv.RegisterBundledAgentsWithRetry(ctx,
				envOr("RMM_BUNDLED_AGENTS_DIR", "/app/agents"),
				os.Getenv("RMM_UPDATE_SIGNING_KEY"),
				envOr("RMM_BUNDLED_AGENTS_CHANNEL", "stable"))
		}
		if enabled["worker"] {
			// gw is nil when the gateway role runs elsewhere; schedule-fired
			// jobs then reach agents via reconnect drain instead.
			wk := worker.New(st, log, gw)
			wk.Box = box
			// Old agent binaries are deleted when the release catalog is
			// trimmed (Settings → Maintenance).
			if blobs != nil {
				wk.Blobs = blobs
			} else {
				wk.Blobs = openBlobs(log)
			}
			go wk.Run(ctx)
		}
	}

	// Serve pre-built web assets when --web-dir is set. Any path that
	// does not match a registered route falls through to the SPA shell.
	if *webDir != "" {
		fsys := os.DirFS(*webDir)
		fileServer := http.FileServer(http.FS(fsys))
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			// Try the exact file first; fall back to index.html so the
			// React router handles client-side navigation.
			if _, err := fs.Stat(fsys, strings.TrimPrefix(r.URL.Path, "/")); err == nil {
				fileServer.ServeHTTP(w, r)
				return
			}
			http.ServeFileFS(w, r, fsys, "index.html")
		})
		log.Info("serving web UI", "dir", *webDir)
	}

	httpSrv := &http.Server{
		Addr:              listenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("rmmserver starting",
			"version", version.Version, "roles", *roles, "listen", listenAddr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		log.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			log.Error("shutdown error", "error", err)
		}
	case err := <-errCh:
		log.Error("server failed", "error", err)
		os.Exit(1)
	}
}
