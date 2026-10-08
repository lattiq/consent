package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// healthcheck probes /healthz on the local API listener so a distroless container, which has
// no curl, can be health-checked.
func healthcheck(ctx context.Context, args []string, stderr io.Writer) error {
	f := newFlags("healthcheck", "", "GET /healthz on the local API listener; exit 0 if it answers ok, 1 otherwise.", stderr)
	addr := f.str("addr", ":8080", "API listen address of the instance to probe")
	if _, err := f.parse(args, 0); err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(*addr)
	if err != nil {
		return fmt.Errorf("--addr: %w", err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/healthz answered %s", resp.Status)
	}
	return nil
}
