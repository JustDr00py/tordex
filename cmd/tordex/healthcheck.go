package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// healthcheck lets container runtimes probe the server; the distroless image
// has no curl or wget.
func healthcheck(getenv func(string) string, stderr io.Writer) int {
	u, err := healthURL(getenv("TORDEX_HTTP_ADDR"))
	if err != nil {
		fmt.Fprintf(stderr, "healthcheck: %v\n", err)
		return 1
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(u)
	if err != nil {
		fmt.Fprintf(stderr, "healthcheck: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "healthcheck: %s returned %d\n", u, resp.StatusCode)
		return 1
	}
	return 0
}

// healthURL turns a listen address into a URL reachable from inside the
// same container.
func healthURL(addr string) (string, error) {
	if addr == "" {
		addr = ":7000"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("bad TORDEX_HTTP_ADDR %q: %w", addr, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
}
