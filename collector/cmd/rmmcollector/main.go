// Command rmmcollector polls server BMCs (HPE iLO via Redfish) and
// reports hardware health to rmmagic.
//
// It is deliberately not part of the agent: it runs as an unprivileged
// user on a host in the out-of-band network, has no remote execution of
// any kind, and the server only lets it read its own BMC targets and
// upload their snapshots. Compromising a monitored server therefore
// yields neither BMC credentials nor a path into the management
// network, and compromising the collector yields read-only iLO accounts.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/codex666-cenotaph/rmmagic/collector/internal/api"
	"github.com/codex666-cenotaph/rmmagic/collector/internal/identity"
	"github.com/codex666-cenotaph/rmmagic/collector/internal/redfish"
	"github.com/codex666-cenotaph/rmmagic/collector/internal/runner"
	"github.com/codex666-cenotaph/rmmagic/shared/version"
)

const (
	defaultStateDir = "/var/lib/rmmcollector"
	serviceUser     = "rmmcollector"
)

func usage() {
	fmt.Fprintf(os.Stderr, `rmmcollector %s — out-of-band hardware monitoring for rmmagic

Usage:
  rmmcollector enroll --server https://RMM --token rmme_... [--state-dir DIR] [--ca-file PEM]
  rmmcollector run [--state-dir DIR] [--ca-file PEM]
  rmmcollector fingerprint HOST[:PORT]   print a BMC's certificate fingerprint
  rmmcollector version
`, version.Version)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "enroll":
		err = cmdEnroll(os.Args[2:])
	case "run":
		err = cmdRun(os.Args[2:])
	case "fingerprint":
		err = cmdFingerprint(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Printf("rmmcollector %s (%s)\n", version.Version, version.Commit)
	case "help", "--help", "-h":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "rmmcollector:", err)
		os.Exit(1)
	}
}

func cmdEnroll(args []string) error {
	fs := flag.NewFlagSet("enroll", flag.ExitOnError)
	server := fs.String("server", "", "rmmagic server URL (https://...)")
	token := fs.String("token", "", "collector enrollment token")
	stateDir := fs.String("state-dir", defaultStateDir, "state directory")
	caFile := fs.String("ca-file", os.Getenv("RMMCOLLECTOR_CA_FILE"), "extra CA bundle for the server certificate")
	_ = fs.Parse(args)
	if *server == "" || *token == "" {
		return errors.New("--server and --token are required")
	}
	if _, err := identity.Load(*stateDir); err == nil {
		return fmt.Errorf("already enrolled (%s); remove it to enroll again", filepath.Join(*stateDir, "identity.json"))
	}
	url, err := api.NormalizeServerURL(*server)
	if err != nil {
		return err
	}
	hc, err := api.HTTPClient(*caFile)
	if err != nil {
		return err
	}
	id, err := identity.New(url)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := api.Enroll(ctx, hc, id, *token); err != nil {
		return err
	}
	if err := id.Save(*stateDir); err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		// Enrolled by root during setup: hand the state to the service user.
		if err := chownTo(*stateDir, serviceUser); err != nil {
			fmt.Fprintf(os.Stderr, "warning: %v; make %s readable by the service user only\n", err, *stateDir)
		}
	}
	fmt.Printf("Enrolled as collector %s.\nStart it with: sudo systemctl enable --now rmmcollector\n", id.CollectorID)
	return nil
}

func chownTo(dir, name string) error {
	u, err := user.Lookup(name)
	if err != nil {
		return fmt.Errorf("user %s not found", name)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	return filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, uid, gid)
	})
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	stateDir := fs.String("state-dir", defaultStateDir, "state directory")
	caFile := fs.String("ca-file", os.Getenv("RMMCOLLECTOR_CA_FILE"), "extra CA bundle for the server certificate")
	allowRoot := fs.Bool("allow-root", false, "run as root (not recommended)")
	_ = fs.Parse(args)
	if os.Geteuid() == 0 && !*allowRoot {
		return errors.New("refusing to run as root; the packaged systemd unit runs as the rmmcollector user")
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	id, err := identity.Load(*stateDir)
	if err != nil {
		return err
	}
	hc, err := api.HTTPClient(*caFile)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log.Info("rmmcollector starting", "version", version.Version, "collector_id", id.CollectorID, "server", id.ServerURL)
	r := &runner.Runner{Server: &api.Client{HTTP: hc, ID: id}, ID: id, Log: log}
	return r.Run(ctx)
}

func cmdFingerprint(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: rmmcollector fingerprint HOST[:PORT]")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	fp, err := redfish.Fingerprint(ctx, args[0])
	if err != nil {
		return err
	}
	fmt.Println(fp)
	return nil
}
