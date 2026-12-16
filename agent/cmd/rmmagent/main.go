// rmmagent is the endpoint agent. Subcommands:
//
//	enroll --server URL --token TOKEN [--state-dir DIR] [--allow-insecure]
//	    one-time enrollment: generates the device keypair locally and
//	    registers with the platform. URL must be https:// (http:// only to
//	    localhost, or with --allow-insecure / RMM_ALLOW_INSECURE=1)
//	run [--state-dir DIR] [--discovery-interval 6h] [--allow-insecure]
//	    connect and serve (systemd entrypoint)
//	discover [--state-dir DIR] [--monitors]
//	    run software discovery once and print the result (diagnostics)
//	packs status [--state-dir DIR]
//	    show the monitoring-pack bundle this agent runs (verified against
//	    the pinned key) and evaluate its detection now
//	packs test --manifest FILE [--monitor ID] [--no-monitors]
//	    pack authoring: run a manifest's detection and script monitors
//	    once on this host and check their output (unsigned, local file)
//	version
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/codex666-cenotaph/rmmagic/agent/internal/conn"
	"github.com/codex666-cenotaph/rmmagic/agent/internal/discovery"
	agentexec "github.com/codex666-cenotaph/rmmagic/agent/internal/exec"
	"github.com/codex666-cenotaph/rmmagic/agent/internal/identity"
	"github.com/codex666-cenotaph/rmmagic/agent/internal/platform"
	"github.com/codex666-cenotaph/rmmagic/agent/internal/update"
	"github.com/codex666-cenotaph/rmmagic/agent/internal/winsvc"
	"github.com/codex666-cenotaph/rmmagic/shared/version"
)

// defaultStateDir is OS-specific: /var/lib/rmmagent on Linux,
// %ProgramData%\rmmagent on Windows.
var defaultStateDir = platform.DefaultStateDir()

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)

	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	switch os.Args[1] {
	case "version":
		fmt.Printf("rmmagent %s (%s, protocol %d)\n",
			version.Version, version.Commit, version.ProtocolVersion)

	case "enroll":
		fs := flag.NewFlagSet("enroll", flag.ExitOnError)
		server := fs.String("server", "", "server base URL, e.g. https://rmm.example.com")
		token := fs.String("token", "", "enrollment token (rmme_...)")
		stateDir := fs.String("state-dir", defaultStateDir, "directory for the device identity")
		allowInsecure := fs.Bool("allow-insecure", false, insecureFlagHelp)
		_ = fs.Parse(os.Args[2:])
		if *server == "" || *token == "" {
			fmt.Fprintln(os.Stderr, "enroll requires --server and --token")
			os.Exit(2)
		}
		if err := conn.Enroll(context.Background(), *server, *token, *stateDir,
			*allowInsecure || conn.InsecureAllowedByEnv()); err != nil {
			log.Error("enrollment failed", "error", err)
			os.Exit(1)
		}
		if err := platform.HardenStateDir(*stateDir); err != nil {
			log.Warn("state directory ACL hardening failed", "error", err)
		}
		log.Info("enrolled", "state_dir", *stateDir)

	case "run":
		fs := flag.NewFlagSet("run", flag.ExitOnError)
		stateDir := fs.String("state-dir", defaultStateDir, "directory with the device identity")
		discoveryInterval := fs.Duration("discovery-interval", conn.DefaultDiscoveryInterval,
			"how often to re-detect installed software (Docker, Kubernetes, ...); the server may override")
		allowInsecure := fs.Bool("allow-insecure", false, insecureFlagHelp)
		_ = fs.Parse(os.Args[2:])

		id, err := identity.Load(*stateDir)
		if err != nil {
			log.Error("no identity — run `rmmagent enroll` first", "error", err)
			os.Exit(1)
		}
		if id.Revoked {
			log.Error("device has been decommissioned; re-enroll to continue")
			os.Exit(1)
		}
		journal, err := agentexec.NewJournal(*stateDir)
		if err != nil {
			log.Error("cannot load command journal", "error", err)
			os.Exit(1)
		}
		if *allowInsecure {
			id.AllowInsecure = true // this run only; not saved
		}
		agent, err := conn.NewAgent(id, log, journal, *stateDir)
		if err != nil {
			log.Error("invalid identity", "error", err)
			if errors.Is(err, conn.ErrInsecureServerURL) {
				rollbackRefusedUpdate(log, *stateDir)
			}
			os.Exit(1)
		}

		agent.DiscoveryInterval = *discoveryInterval

		log.Info("rmmagent starting", "version", version.Version, "device_id", id.DeviceID)

		if winsvc.IsService() {
			if err := winsvc.Run(winsvc.ServiceName, agent, log); err != nil {
				log.Error("service run failed", "error", err)
				os.Exit(1)
			}
			return
		}

		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()

		if err := agent.Run(ctx); err != nil {
			if errors.Is(err, conn.ErrDecommissioned) {
				id.Revoked = true
				_ = identity.Save(*stateDir, id)
				log.Warn("decommissioned; identity marked revoked")
				os.Exit(0)
			}
			log.Error("agent stopped", "error", err)
			os.Exit(1)
		}

	case "discover":
		fs := flag.NewFlagSet("discover", flag.ExitOnError)
		stateDir := fs.String("state-dir", defaultStateDir, "directory with local discovery rules (discovery.d)")
		monitors := fs.Bool("monitors", false, "also run the monitors of active software")
		_ = fs.Parse(os.Args[2:])
		eng := discovery.NewEngine(log, *stateDir)
		eng.StateDir = "" // diagnostics only: don't touch the service's persisted state
		out := map[string]any{"report": eng.Discover(context.Background())}
		if *monitors {
			out["monitors"] = eng.CollectMonitors(context.Background())
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)

	case "packs":
		os.Exit(packsCommand(log, os.Args[2:]))

	case "install-service":
		fs := flag.NewFlagSet("install-service", flag.ExitOnError)
		stateDir := fs.String("state-dir", defaultStateDir, "directory for the device identity")
		_ = fs.Parse(os.Args[2:])
		exe, err := os.Executable()
		if err != nil {
			log.Error("cannot determine executable path", "error", err)
			os.Exit(1)
		}
		if err := winsvc.Install(exe, *stateDir); err != nil {
			log.Error("service installation failed", "error", err)
			os.Exit(1)
		}
		log.Info("service installed", "name", winsvc.ServiceName, "state_dir", *stateDir)

	case "uninstall-service":
		if err := winsvc.Uninstall(); err != nil {
			log.Error("service uninstallation failed", "error", err)
			os.Exit(1)
		}
		log.Info("service removed", "name", winsvc.ServiceName)

	default:
		usage()
		os.Exit(2)
	}
}

const insecureFlagHelp = "allow a plain-HTTP server URL on a remote host (unencrypted, " +
	"unauthenticated: trusted test networks only); also RMM_ALLOW_INSECURE=1"

// rollbackRefusedUpdate handles an agent that auto-updated into this
// version while enrolled against a plain-HTTP server: the new binary
// refuses to start, and the update watchdog (armed only once running)
// would never fire, leaving the device unmanageable. Put the previous
// binary back so the device stays reachable and the operator can re-point
// it to https:// (or opt in) and update again.
func rollbackRefusedUpdate(log *slog.Logger, stateDir string) {
	m, pending := update.PendingMarker(stateDir)
	if !pending {
		return
	}
	log.Warn("this update refuses the plain-HTTP server URL; rolling back to the previous binary",
		"version", m.Version)
	if err := update.Rollback(stateDir); err != nil {
		log.Error("rollback failed", "error", err)
		return
	}
	// Exit 0: the service manager restarts the restored binary.
	os.Exit(0)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: rmmagent <enroll|run|discover|packs|install-service|uninstall-service|version> [flags]")
}
