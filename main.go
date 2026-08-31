// Command localbuffer runs a shared clipboard: text, files and images dropped
// on one device show up instantly on every other device pointed at the same
// address.
package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/LoopCh/localBuffer/internal/config"
	"github.com/LoopCh/localBuffer/internal/server"
	"github.com/LoopCh/localBuffer/internal/store"
)

//go:embed all:web
var webFS embed.FS

func main() {
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "localbuffer: "+err.Error())
		os.Exit(1)
	}
}

func run(args []string) error {
	cfg, err := config.Load(args)
	if err != nil {
		return err
	}
	logger := log.New(os.Stdout, "", log.LstdFlags)

	st, err := store.Open(cfg.DataDir, store.Options{
		TTL: cfg.TTL, MaxItems: cfg.MaxItems, Quota: cfg.Quota,
	})
	if err != nil {
		return err
	}

	assets, err := fs.Sub(webFS, "web")
	if err != nil {
		return err
	}
	if cfg.WebDir != "" {
		assets = os.DirFS(cfg.WebDir)
		logger.Printf("serving the UI from %s instead of the embedded copy", cfg.WebDir)
	}

	srv, err := server.New(cfg, st, assets, logger)
	if err != nil {
		return err
	}

	httpSrv := &http.Server{
		Handler: srv.Handler(),
		// Uploads can legitimately take minutes, so no global write timeout;
		// the header timeout still protects against slowloris-style clients.
		ReadHeaderTimeout: 20 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Addr, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go janitor(ctx, st, logger)

	printBanner(cfg, ln, logger)

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	logger.Println("shutting down...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpSrv.Shutdown(shutdownCtx)
}

// janitor applies retention rules on a timer so items expire even while nobody
// is using the server.
func janitor(ctx context.Context, st *store.Store, logger *log.Logger) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if n := st.Sweep(); n > 0 {
				logger.Printf("janitor: removed %d expired item(s)", n)
			}
		}
	}
}

func printBanner(cfg *config.Config, ln net.Listener, logger *log.Logger) {
	logger.Printf("localBuffer %s listening on %s", server.Version, ln.Addr())
	for _, u := range localURLs(ln) {
		logger.Printf("  → %s", u)
	}
	retention := "items are kept forever"
	if cfg.TTL > 0 {
		retention = "items expire after " + cfg.TTL.String()
	}
	logger.Printf("data: %s | %s | max upload %s | quota %s",
		cfg.DataDir, retention, config.FormatBytes(cfg.MaxUpload), config.FormatBytes(cfg.Quota))

	if cfg.Password == "" {
		if isPublicBind(ln.Addr()) {
			logger.Println("WARNING: no password set and the server is reachable from the network.")
			logger.Println("         Anyone who can reach this port can read and write your buffer.")
			logger.Println("         Start with -password (or LB_PASSWORD) to lock it down.")
		} else {
			logger.Println("no password set (fine for a local-only server)")
		}
	}
}

// localURLs builds the addresses to hand the user at startup.
func localURLs(ln net.Listener) []string {
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return nil
	}
	port := fmt.Sprint(addr.Port)
	if !addr.IP.IsUnspecified() {
		return []string{"http://" + net.JoinHostPort(addr.IP.String(), port)}
	}
	urls := []string{"http://" + net.JoinHostPort("localhost", port)}
	ifaces, err := net.InterfaceAddrs()
	if err != nil {
		return urls
	}
	for _, a := range ifaces {
		ipnet, ok := a.(*net.IPNet)
		if !ok || ipnet.IP.IsLoopback() || ipnet.IP.To4() == nil {
			continue
		}
		urls = append(urls, "http://"+net.JoinHostPort(ipnet.IP.String(), port))
	}
	return urls
}

func isPublicBind(addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return !strings.Contains(addr.String(), "127.0.0.1")
	}
	return !tcp.IP.IsLoopback()
}
