package api

import (
	"net"
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestWithListenerServesConnectionsQueuedBeforeStart(t *testing.T) {
	listener, errListen := net.Listen("tcp", "127.0.0.1:0")
	if errListen != nil {
		t.Fatal(errListen)
	}
	cfg := &config.Config{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port}
	server := NewServer(cfg, nil, nil, "", WithListener(listener))

	status := make(chan int, 1)
	go func() {
		resp, errGet := http.Get("http://" + listener.Addr().String() + "/healthz")
		if errGet != nil {
			t.Error(errGet)
			status <- 0
			return
		}
		_ = resp.Body.Close()
		status <- resp.StatusCode
	}()
	started := make(chan error, 1)
	go func() { started <- server.Start() }()
	if got := <-status; got != http.StatusOK {
		t.Fatalf("status = %d", got)
	}
	if errStop := server.Stop(t.Context()); errStop != nil {
		t.Fatal(errStop)
	}
	<-started
}
