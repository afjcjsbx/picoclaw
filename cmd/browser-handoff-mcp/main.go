package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/handoff"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr *os.File) int {
	logger := log.New(stderr, "browser-handoff-mcp: ", log.LstdFlags)
	cfg, err := parseConfig(args, os.Getenv, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "browser-handoff-mcp: %v\n", err)
		return 2
	}

	service := handoff.NewService(handoff.WithPublicURL(cfg.PublicURL))
	defer service.CloseAll()
	pages := &pageServer{cfg: cfg, handler: service.Handler(), logf: logger.Printf}
	toolSrv := newHandoffToolServer(service, cfg, pages.ensure, logger.Printf)
	server := newMCPServer(toolSrv)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	exitCode := 0
	if err = server.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
		logger.Printf("mcp server: %v", err)
		exitCode = 1
	}
	stop()
	service.CloseAll()
	pages.shutdown(3 * time.Second)
	return exitCode
}

// pageServer serves the handoff pages and live view WebSocket. It binds its
// port when the first handoff starts, not at process start: PicoClaw launches
// this server for `picoclaw mcp list/show` probes and restarts, and an eager
// bind on a fixed port made those fail with "address already in use" whenever
// another instance was running.
type pageServer struct {
	cfg     serverConfig
	handler http.Handler
	logf    func(format string, args ...any)

	mu      sync.Mutex
	server  *http.Server
	baseURL string
}

// ensure binds the listener once and returns the base URL for handoff links. A
// failed bind is not remembered, so the next handoff tries again.
func (p *pageServer) ensure() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.server != nil {
		return p.baseURL, nil
	}
	listener, err := net.Listen("tcp", p.cfg.ListenAddr)
	if err != nil {
		return "", fmt.Errorf("listen %s: %w", p.cfg.ListenAddr, err)
	}
	baseURL, err := p.cfg.handoffBaseURL(listener.Addr())
	if err != nil {
		_ = listener.Close()
		return "", fmt.Errorf("resolve handoff base url: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle(handoff.HandoffPathPrefix, p.handler)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			p.logf("http server: %v", err)
		}
	}()
	p.server, p.baseURL = srv, baseURL
	return baseURL, nil
}

func (p *pageServer) shutdown(timeout time.Duration) {
	p.mu.Lock()
	srv := p.server
	p.mu.Unlock()
	if srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
