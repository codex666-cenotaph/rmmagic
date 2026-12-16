package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"time"

	"github.com/codex666-cenotaph/rmmagic/agent/internal/discovery"
	"github.com/codex666-cenotaph/rmmagic/agent/internal/identity"
	"github.com/codex666-cenotaph/rmmagic/agent/internal/packrun"
)

// packsCommand implements `rmmagent packs status|test`. Returns the exit
// code.
func packsCommand(log *slog.Logger, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: rmmagent packs <status|test> [flags]")
		return 2
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	ctx := context.Background()
	switch args[0] {
	case "status":
		fs := flag.NewFlagSet("packs status", flag.ExitOnError)
		stateDir := fs.String("state-dir", defaultStateDir, "directory with the device identity and the stored bundle")
		_ = fs.Parse(args[1:])
		id, err := identity.Load(*stateDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "no identity:", err)
			return 1
		}
		var key ed25519.PublicKey
		if b, err := base64.StdEncoding.DecodeString(id.CommandKey); err == nil && len(b) == ed25519.PublicKeySize {
			key = b
		}
		eng := discovery.NewEngine(log, *stateDir)
		eng.StateDir = ""
		r := &packrun.Runner{Log: log, StateDir: *stateDir, DeviceID: id.DeviceID,
			PinnedKey: func() ed25519.PublicKey { return key }, Env: discovery.DefaultEnv(), Software: eng.Installed}
		out := map[string]any{"device_id": id.DeviceID, "key_pinned": key != nil}
		if err := r.Load(); err != nil {
			out["bundle_error"] = err.Error()
		}
		r.Detect(ctx) // probes only; monitors are not started
		issued, expires, packs := r.Status()
		out["issued_at"], out["expires_at"], out["packs"] = issued, expires, packs
		_ = enc.Encode(out)
		return 0

	case "test":
		fs := flag.NewFlagSet("packs test", flag.ExitOnError)
		manifest := fs.String("manifest", "", "pack manifest (JSON) to test")
		monitor := fs.String("monitor", "", "run only this script monitor")
		noMonitors := fs.Bool("no-monitors", false, "only evaluate detection")
		_ = fs.Parse(args[1:])
		if *manifest == "" {
			fmt.Fprintln(os.Stderr, "packs test requires --manifest")
			return 2
		}
		raw, err := os.ReadFile(*manifest)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		pk, decl, err := packrun.PackFromManifest(raw, runtime.GOOS)
		if err != nil {
			fmt.Fprintln(os.Stderr, "manifest:", err)
			return 1
		}
		eng := discovery.NewEngine(log, "")
		for _, pr := range pk.Probes {
			if pr.Type == "software" {
				eng.Discover(ctx) // software probes read what discovery finds
				break
			}
		}
		r := &packrun.Runner{Log: log, Env: discovery.DefaultEnv(), Software: eng.Installed}
		r.UseLocalPack(pk)
		detection := r.Detect(ctx)
		_, _, status := r.Status()
		out := map[string]any{"pack_id": pk.PackID, "os": runtime.GOOS,
			"detection": detection[pk.PackID].String(), "probes": status[0].Probes}
		code := 0
		if !*noMonitors {
			var runs []map[string]any
			for _, m := range pk.Monitors {
				if *monitor != "" && m.MonitorID != *monitor {
					continue
				}
				rep, err := r.RunMonitorOnce(ctx, pk.PackID, m.MonitorID)
				if err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 1
				}
				run := map[string]any{"monitor_id": m.MonitorID, "exit_code": rep.ExitCode, "timed_out": rep.TimedOut,
					"duration": rep.FinishedAt.Sub(rep.StartedAt).Round(time.Millisecond).String(),
					"stdout":   rep.Stdout, "stderr": rep.Stderr, "error": rep.Error, "output_ok": true}
				if err := packrun.CheckOutput(rep, decl[m.MonitorID]); err != nil {
					run["output_ok"], run["output_error"] = false, err.Error()
					code = 3
				}
				runs = append(runs, run)
			}
			if *monitor != "" && len(runs) == 0 {
				fmt.Fprintf(os.Stderr, "no script monitor %q for %s in the manifest\n", *monitor, runtime.GOOS)
				return 1
			}
			out["monitors"] = runs
		}
		_ = enc.Encode(out)
		return code
	}
	fmt.Fprintln(os.Stderr, "usage: rmmagent packs <status|test> [flags]")
	return 2
}
