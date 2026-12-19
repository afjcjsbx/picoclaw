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

	listener, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		logger.Printf("listen %s: %v", cfg.ListenAddr, err)
		return 1
	}
	defer listener.Close()

	baseURL, err := cfg.handoffBaseURL(listener.Addr())
	if err != nil {
		logger.Printf("resolve handoff base url: %v", err)
		return 1
	}

	service := handoff.NewService()
	defer service.CloseAll()
	mux := http.NewServeMux()
	mux.Handle(handoff.HandoffPathPrefix, service.Handler())
	httpServer := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- httpServer.Serve(listener)
	}()

	toolSrv := newHandoffToolServer(service, cfg, baseURL, logger.Printf)
	server := newMCPServer(toolSrv)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	mcpErr := make(chan error, 1)
	go func() {
		mcpErr <- server.Run(ctx, &mcp.StdioTransport{})
	}()

	exitCode := 0
	select {
	case err = <-mcpErr:
		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Printf("mcp server: %v", err)
			exitCode = 1
		}
	case err = <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Printf("http server: %v", err)
			exitCode = 1
		}
	case <-ctx.Done():
	}
	stop()
	service.CloseAll()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	_ = httpServer.Shutdown(shutdownCtx)
	cancel()
	return exitCode
}
