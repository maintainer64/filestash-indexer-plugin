package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"time"
)

var version = "dev"

func main() {
	if e := run(os.Args[1:]); e != nil {
		log.Print(e)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 && args[0] == "smart-pilot" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		return smartPilot(ctx, args[1:], os.Stdout)
	}
	if len(args) > 0 && args[0] == "previews" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		return runPreviews(ctx, args[1:], os.Stdout)
	}
	if len(args) > 0 && args[0] == "init" {
		return runInit(args[1:], os.Stdout)
	}
	if len(args) > 0 && args[0] == "mcp" {
		return mcpCommand(args[1:])
	}
	if len(args) == 1 && args[0] == "version" {
		fmt.Println(version)
		return nil
	}
	if len(args) < 1 || (args[0] != "scan" && args[0] != "serve") {
		return errors.New(initUsage + "\n" + previewUsage + "\nusage: filestash-indexer scan|serve --root ABS --state ABS [--token-file ABS] or filestash-indexer mcp issue|list|revoke or version")
	}
	opts := flag.NewFlagSet(args[0], flag.ContinueOnError)
	root := opts.String("root", "", "existing read-only library directory")
	state := opts.String("state", "", "existing private directory outside the library")
	tokenFile := opts.String("token-file", "", "private file with a random API token, required for serve")
	photoTokenFile := opts.String("photo-search-token-file", "", "optional separate read-only Immich View ranking credential")
	adminFile := opts.String("admin-token-file", "", "optional separate private token for Filestash admin requests")
	port := opts.Int("port", 8335, "loopback API port")
	metricsPort := opts.Int("metrics-port", 0, "optional loopback port for aggregate Prometheus metrics")
	mcpPort := opts.Int("mcp-port", 0, "optional loopback MCP port (independent scoped credentials)")
	smartCache := opts.String("smart-cache", "", "private thumbnails-v1 directory (defaults to --mcp-cache)")
	mcpCache := opts.String("mcp-cache", "", "optional absolute path to a private Filestash thumbnail cache")
	watch := opts.Bool("watch", nativeWatch && args[0] == "serve", "Windows recursive notifications with SQLite queue")
	legacy := opts.Duration("interval", 0, "deprecated, ignored (no scheduled scans)")
	if err := opts.Parse(args[1:]); err != nil {
		return err
	}
	if *watch && (args[0] != "serve" || !nativeWatch) {
		return errors.New("--watch requires Windows serve")
	}
	if *legacy != 0 {
		log.Print("--interval is deprecated and ignored, scheduled scans are disabled")
	}
	if opts.NArg() != 0 || *root == "" || *state == "" {
		return errors.New("provide --root and --state only as explicit absolute paths")
	}
	if *metricsPort < 0 || *metricsPort > 65535 || (*metricsPort != 0 && (args[0] != "serve" || *metricsPort == *port)) {
		return errors.New("invalid metrics port")
	}
	if *mcpPort < 0 || *mcpPort > 65535 || (*mcpPort != 0 && (args[0] != "serve" || *mcpPort == *port || *mcpPort == *metricsPort)) || (*mcpPort == 0 && *mcpCache != "") {
		return errors.New("invalid MCP port or cache option")
	}
	var token string
	admin := adminAPI{mcpPort: *mcpPort, previews: *mcpCache != ""}
	if args[0] != "serve" && *photoTokenFile != "" {
		return errors.New("--photo-search-token-file requires serve")
	}
	if args[0] != "serve" && *adminFile != "" {
		return errors.New("--admin-token-file requires serve")
	}
	if args[0] == "serve" {
		if *port < 1 || *port > 65535 {
			return errors.New("invalid port")
		}
		source, e := canonical(*root)
		if e != nil {
			return e
		}
		token, e = serviceSecret(source, *tokenFile)
		if e != nil {
			return e
		}
		if *adminFile != "" {
			admin.token, e = serviceSecret(source, *adminFile)
			if e != nil || admin.token == token {
				return errors.New("provide a separate valid --admin-token-file outside the library")
			}
		}
		if *photoTokenFile != "" {
			admin.photoToken, e = serviceSecret(source, *photoTokenFile)
			if e != nil || admin.photoToken == token || admin.photoToken == admin.token {
				return errors.New("provide a separate valid --photo-search-token-file outside the library")
			}
		}
	}
	c, e := openCatalog(*root, *state)
	if e != nil {
		return e
	}
	defer c.close()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if args[0] == "scan" {
		stats, e := c.scan(ctx)
		if e != nil {
			return e
		}
		if e = c.scanLive(ctx, 0); e != nil {
			return e
		}
		return json.NewEncoder(os.Stdout).Encode(stats)
	}
	if *smartCache == "" {
		*smartCache = *mcpCache
	}
	if *smartCache != "" {
		cache, err := canonical(*smartCache)
		if err != nil {
			return err
		}
		for _, dir := range []string{c.root.Name(), filepath.Dir(c.smartDir)} {
			if within(dir, cache) || within(cache, dir) {
				return errors.New("smart cache must be separate from root and state")
			}
		}
		c.smart.cache, err = os.OpenRoot(cache)
		if err != nil {
			return err
		}
		defer c.smart.cache.Close()
	}
	if *mcpPort != 0 {
		closeMCP, err := c.startMCP(*mcpPort, *mcpCache, *state)
		if err != nil {
			return err
		}
		defer closeMCP()
	}
	if *metricsPort > 0 {
		l, e := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(*metricsPort))
		if e != nil {
			return e
		}
		srv := &http.Server{Handler: http.HandlerFunc(c.metrics), ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 6 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 4096}
		defer srv.Close()
		go srv.Serve(l)
	}
	if *watch {
		backgroundPriority()
	}
	return c.serve(ctx, token, *port, *watch, admin)
}

func (c *catalog) serve(parent context.Context, token string, port int, watch bool, admin adminAPI) error {
	ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	srv := http.Server{Handler: c.api(token, admin), ReadTimeout: 10 * time.Second, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 80 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
	stopSmart := c.startSmart(ctx)
	defer stopSmart()
	liveDone := make(chan struct{})
	go func() { defer close(liveDone); c.liveWorker(ctx) }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.monitor(ctx, watch)
	}()
	go func() { <-ctx.Done(); _ = srv.Close() }()
	err = srv.Serve(ln)
	cancel()
	<-done
	<-liveDone
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
