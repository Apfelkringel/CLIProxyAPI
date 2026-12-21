package cmd

import (
	"context"
	"errors"
	"net"
	"testing"
)

func TestWaitForListenerTakesOverReleasedAddress(t *testing.T) {
	old, errListen := net.Listen("tcp", "127.0.0.1:0")
	if errListen != nil {
		t.Fatal(errListen)
	}
	addr := old.Addr().String()

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, errWait := waitForListener(canceled, addr); !errors.Is(errWait, context.Canceled) {
		t.Fatalf("canceled wait error = %v", errWait)
	}

	type result struct {
		listener net.Listener
		err      error
	}
	done := make(chan result, 1)
	go func() {
		listener, errWait := waitForListener(t.Context(), addr)
		done <- result{listener, errWait}
	}()
	if errClose := old.Close(); errClose != nil {
		t.Fatal(errClose)
	}
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	defer func() { _ = got.listener.Close() }()
	if got.listener.Addr().String() != addr {
		t.Fatalf("address = %s, want %s", got.listener.Addr(), addr)
	}
}

func TestWaitForListenerReportsOtherErrors(t *testing.T) {
	if _, errWait := waitForListener(t.Context(), "127.0.0.1:99999"); errWait == nil {
		t.Fatal("invalid address accepted")
	}
}
