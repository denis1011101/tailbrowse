package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type chromium struct {
	mu      sync.Mutex
	command *exec.Cmd
	done    chan struct{}
	closing bool
}

func (c *chromium) start() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing {
		return errors.New("browser service is stopping")
	}
	if c.command != nil {
		return nil
	}
	command := exec.Command("chromium", "--user-data-dir=/browser/profile",
		"--ozone-platform=x11", "--password-store=basic", "--no-first-run", "--no-default-browser-check",
		"--start-maximized", "--restore-last-session")
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	if err := command.Start(); err != nil {
		return err
	}
	c.command = command
	done := make(chan struct{})
	c.done = done
	go func() {
		err := command.Wait()
		c.mu.Lock()
		c.command = nil
		c.mu.Unlock()
		close(done)
		if err != nil {
			log.Printf("Chromium exited: %v", err)
		}
	}()
	return nil
}

func (c *chromium) stop() {
	c.mu.Lock()
	c.closing = true
	command, done := c.command, c.done
	c.mu.Unlock()
	if command == nil {
		return
	}
	_ = command.Process.Signal(syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = command.Process.Kill()
	}
}

func runBrowser() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	socket := env("TAILBROWSE_BROWSER_SOCKET", "/socket/browser.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0755); err != nil {
		return err
	}
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(socket, 0660); err != nil {
		return err
	}

	var browser chromium
	defer browser.stop()
	proxy := browserProxy(&http.Transport{
		DialContext:           (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		ResponseHeaderTimeout: 10 * time.Second,
	}, "127.0.0.1:6080")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /websockify", func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "WebSocket required", http.StatusUpgradeRequired)
			return
		}
		if err := browser.start(); err != nil {
			internalError(w, err)
			return
		}
		proxy.ServeHTTP(w, r)
	})
	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
