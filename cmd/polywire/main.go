package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	pwruntime "github.com/meimingqi222/polywire/kernel/runtime"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/kernel/update"
)

var version = "0.2.0-dev"

func main() {
	if len(os.Args) < 2 {
		runServe(nil)
		return
	}
	switch os.Args[1] {
	case "serve":
		runServe(os.Args[2:])
	case "import":
		runImport(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Printf("polywire %s\n", version)
	case "update":
		runUpdate(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "Usage: polywire <serve|import|update|version> [flags]\n")
		os.Exit(2)
	}
}

func runUpdate(args []string) {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	apply := fs.Bool("apply", false, "download and replace the running CLI binary")
	_ = fs.Parse(args)

	checker := update.NewChecker()
	st, err := checker.Check(context.Background(), version)
	if err != nil {
		log.Fatalf("check update: %v", err)
	}
	if !st.UpdateAvailable {
		fmt.Printf("polywire %s is up to date\n", version)
		return
	}
	fmt.Printf("update available: %s -> %s (%s)\n", version, st.LatestVersion, st.AssetName)
	if !*apply {
		fmt.Println("run 'polywire update --apply' to install")
		return
	}
	assets, err := loadUpdateAssets(checker.FeedURL)
	if err != nil {
		log.Fatalf("load release assets: %v", err)
	}
	asset, err := update.SelectAsset(assets, runtime.GOOS, runtime.GOARCH, "cli")
	if err != nil {
		log.Fatalf("select asset: %v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		log.Fatalf("locate executable: %v", err)
	}
	partial, err := update.Download(context.Background(), asset, update.Options{})
	if err != nil {
		log.Fatalf("download update: %v", err)
	}
	staged := exe + ".new"
	if err := update.ExtractBinary(partial, staged, filepath.Base(exe)); err != nil {
		log.Fatalf("extract update: %v", err)
	}
	pending, err := update.ReplaceBinary(staged, exe)
	if err != nil {
		log.Fatalf("install update: %v", err)
	}
	if pending != "" {
		fmt.Printf("staged update at %s; rename it over %s after exiting\n", pending, exe)
		return
	}
	fmt.Printf("updated to %s\n", st.LatestVersion)
}

func loadUpdateAssets(feedURL string) ([]update.Asset, error) {
	resp, err := http.Get(feedURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var m update.Manifest
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, err
	}
	return m.Assets, nil
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	host := fs.String("host", "", "gateway bind host (default 127.0.0.1 or saved setting)")
	port := fs.Int("port", 4141, "bind port")
	dataDir := fs.String("data-dir", pwruntime.DefaultDataDir(), "data directory")
	mode := fs.String("mode", "server", "runtime mode: server | desktop")
	apiKey := fs.String("api-key", os.Getenv("POLYWIRE_API_KEY"), "optional inference API key")
	adminKey := fs.String("admin-key", os.Getenv("POLYWIRE_ADMIN_KEY"), "optional admin Control Plane key")
	maxConc := fs.Int("max-concurrency", 0, "max concurrent requests per credential (0 = unlimited)")
	_ = fs.Parse(args)

	gw, err := pwruntime.Start(context.Background(), pwruntime.Config{
		Host:           *host,
		Port:           *port,
		DataDir:        *dataDir,
		Mode:           *mode,
		Version:        version,
		APIKey:         *apiKey,
		AdminKey:       *adminKey,
		MaxConcurrency: *maxConc,
	})
	if err != nil {
		log.Fatalf("start polywire: %v", err)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = gw.Shutdown(ctx)
}

func runImport(args []string) {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	from := fs.String("from", "", "path to copilot-api provider-connections.json")
	dataDir := fs.String("data-dir", pwruntime.DefaultDataDir(), "Polywire target data directory")
	apply := fs.Bool("apply", false, "write imported connections to Polywire data-dir (default dry-run)")
	_ = fs.Parse(args)

	if *from == "" {
		log.Fatalf("import requires --from <path-to-provider-connections.json>")
	}
	raw, err := os.ReadFile(*from)
	if err != nil {
		log.Fatalf("read %s: %v", *from, err)
	}
	targetPath := filepath.Join(*dataDir, "provider-connections.json")
	connStore := store.NewConnectionStore(targetPath)
	if err := connStore.Load(); err != nil {
		log.Fatalf("load existing target store: %v", err)
	}
	if err := connStore.ImportJSON(raw, false); err != nil {
		log.Fatalf("import json failed: %v", err)
	}
	conns := connStore.List()
	fmt.Printf("Parsed %d connections from %s\n", len(conns), *from)
	if !*apply {
		fmt.Println("Dry-run complete. Re-run with --apply to save.")
		return
	}
	if err := connStore.Save(); err != nil {
		log.Fatalf("save imported connections: %v", err)
	}
	fmt.Printf("Saved %d connections to %s\n", len(conns), targetPath)
}
