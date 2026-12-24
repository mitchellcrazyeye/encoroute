// Command encoroute is the Encoroute media server and signal router.
//
//	encoroute [serve]      run the server (default)
//	encoroute healthcheck  exit 0 if the local server is healthy (used by Docker)
//	encoroute genkey       print a new random master key for ENCOROUTE_MASTER_KEY
//	encoroute version      print the version
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"signalmedia.live/encoroute/internal/app"
	"signalmedia.live/encoroute/internal/config"
	"signalmedia.live/encoroute/internal/secrets"
)

var version = "dev"

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "serve":
		os.Exit(serve())
	case "healthcheck":
		os.Exit(healthcheck())
	case "genkey":
		fmt.Println(secrets.GenerateKey())
	case "version", "-v", "--version":
		fmt.Println(version)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (serve | healthcheck | genkey | version)\n", cmd)
		os.Exit(2)
	}
}

func serve() int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		return 1
	}
	log := app.NewLogger(cfg)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, cfg, log, version); err != nil {
		log.Error("fatal", "err", err)
		return 1
	}
	return 0
}

func healthcheck() int {
	addr := os.Getenv("ENCOROUTE_HTTP_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + addr + "/api/v1/health")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "unhealthy:", resp.Status)
		return 1
	}
	return 0
}
