package management

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

const antigravityUsageOutput = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[
{"name":"Gemini Models","description":"Models within this group: Gemini Neon","buckets":[
 {"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0,"reset_time":"2026-12-24T09:00:08Z"},
 {"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","disabled":true,"remaining_fraction":1}]},
{"name":"Claude and GPT models","buckets":[
 {"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.37,"reset_time":"2026-12-24T13:24:38Z"},
 {"id":"3p-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":1}]}]}}}`

func useAntigravityLimits(t *testing.T, find func() (string, error), run func(context.Context, string) ([]byte, error)) {
	t.Helper()
	previous := localAntigravityLimits
	localAntigravityLimits = &antigravityLimits{find: find, run: run}
	t.Cleanup(func() { localAntigravityLimits = previous })
}

func serveLimits(handle gin.HandlerFunc) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	handle(c)
	return recorder
}

func installed() (string, error) { return "agy", nil }

func TestAntigravityLimitsReportWindowsThatApply(t *testing.T) {
	useAntigravityLimits(t, installed, func(context.Context, string) ([]byte, error) {
		return []byte(antigravityUsageOutput), nil
	})
	response := serveLimits((&Handler{}).GetAntigravityLimits)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", response.Code, response.Body)
	}
	body := response.Body.String()
	for _, want := range []string{
		`"bucketId":"gemini-weekly"`, `"remainingFraction":0,`, `"resetTime":"2026-12-24T09:00:08Z"`,
		`"bucketId":"3p-weekly"`, `"remainingFraction":0.37`, `"bucketId":"3p-5h"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %s: %s", want, body)
		}
	}
	if strings.Contains(body, "gemini-5h") {
		t.Errorf("a window that does not apply is reported: %s", body)
	}
}

func TestAntigravityLimitsWithoutCLI(t *testing.T) {
	useAntigravityLimits(t, func() (string, error) { return "", errAntigravityCLIMissing }, func(context.Context, string) ([]byte, error) {
		t.Error("nothing to run")
		return nil, nil
	})
	if response := serveLimits((&Handler{}).GetAntigravityLimits); response.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", response.Code)
	}
	if body := serveLimits((&Handler{}).GetLimitSources).Body.String(); body != `{"sources":[]}` {
		t.Errorf("sources = %s", body)
	}
}

func TestAntigravityLimitsHideCLIFailureDetails(t *testing.T) {
	for name, run := range map[string]func(context.Context, string) ([]byte, error){
		"exit":       func(context.Context, string) ([]byte, error) { return nil, errors.New("secret detail") },
		"no json":    func(context.Context, string) ([]byte, error) { return []byte("secret detail"), nil },
		"signed out": func(context.Context, string) ([]byte, error) { return []byte(`{"status":"secret detail"}`), nil },
		"no limits":  func(context.Context, string) ([]byte, error) { return []byte(`{"status":"SUCCESS"}`), nil },
	} {
		t.Run(name, func(t *testing.T) {
			useAntigravityLimits(t, installed, run)
			response := serveLimits((&Handler{}).GetAntigravityLimits)
			if response.Code != http.StatusBadGateway || strings.Contains(response.Body.String(), "secret") {
				t.Errorf("status = %d, body %s", response.Code, response.Body)
			}
		})
	}
}

func TestAntigravityLimitsShareOneRun(t *testing.T) {
	for name, tc := range map[string]struct {
		failure error
		maxAge  time.Duration
	}{
		"success": {nil, antigravityLimitsMaxAge},
		"failure": {errors.New("failed"), antigravityLimitsRetryAfter},
	} {
		t.Run(name, func(t *testing.T) {
			runs := 0
			limits := &antigravityLimits{find: installed, run: func(context.Context, string) ([]byte, error) {
				runs++
				return []byte(antigravityUsageOutput), tc.failure
			}}
			var wait sync.WaitGroup
			for range 8 {
				wait.Go(func() { _, _ = limits.read() })
			}
			wait.Wait()
			if runs != 1 {
				t.Errorf("runs = %d, want 1", runs)
			}
			limits.readAt = time.Now().Add(-tc.maxAge)
			_, _ = limits.read()
			if runs != 2 {
				t.Errorf("runs after expiry = %d, want 2", runs)
			}
		})
	}
}

func TestAntigravityCLIGetsNoProxySecrets(t *testing.T) {
	env := antigravityCLIEnv(func(name string) (string, bool) { return "value", true })
	if !slices.Contains(env, "HOME=value") {
		t.Error("the CLI needs HOME to find its login")
	}
	if runtime.GOOS == "windows" {
		t.Skip("runs a shell script")
	}
	t.Setenv("MANAGEMENT_PASSWORD", "secret")
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$*\"\nenv\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	output, err := runAntigravityUsage(context.Background(), bin)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(output), "usage --json\n") || strings.Contains(string(output), "secret") {
		t.Errorf("unexpected arguments or environment: %s", output)
	}
}

func TestAntigravityCLIStopsAtTheDeadline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs a shell script")
	}
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := runAntigravityUsage(ctx, bin); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline", err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
}
