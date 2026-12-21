package cmd

import (
	"context"
	"errors"
	"net"
	"syscall"
	"time"
)

// takeoverEnv set to "1" makes the service wait until its address is free instead
// of failing. A new process can then replace a running one: it binds the address
// as soon as the old process stops accepting, before any other startup work, so
// new connections queue instead of being refused.
const takeoverEnv = "CLIPROXY_TAKEOVER"

const takeoverPollInterval = time.Millisecond

func waitForListener(ctx context.Context, addr string) (net.Listener, error) {
	ticker := time.NewTicker(takeoverPollInterval)
	defer ticker.Stop()
	for {
		if errCtx := ctx.Err(); errCtx != nil {
			return nil, errCtx
		}
		listener, errListen := net.Listen("tcp", addr)
		if !errors.Is(errListen, syscall.EADDRINUSE) {
			return listener, errListen
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}
