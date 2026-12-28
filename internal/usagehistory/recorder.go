package usagehistory

import (
	"context"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/clienterror"
	internallogging "github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	log "github.com/sirupsen/logrus"
)

var current atomic.Pointer[Store]

func init() { coreusage.RegisterNamedPlugin("usage-history", recorder{}) }

// Start records into a folder below the auth directory until Stop.
func Start(authDir string) {
	store, err := Open(filepath.Join(authDir, "usage-history"))
	if err != nil {
		log.Warnf("usage history is off: %v", err)
		return
	}
	if old := current.Swap(store); old != nil {
		_ = old.Close()
	}
}

// Stop writes the last totals.
func Stop() {
	if store := current.Swap(nil); store != nil {
		if err := store.Close(); err != nil {
			log.Warnf("usage history: %v", err)
		}
	}
}

// Current returns the running store, or nil.
func Current() *Store { return current.Load() }

type recorder struct{}

func (recorder) HandleUsage(ctx context.Context, record coreusage.Record) {
	store := Current()
	if store == nil {
		return
	}
	at := record.RequestedAt
	if at.IsZero() {
		at = time.Now()
	}
	for _, limit := range limitsFromHeaders(record.ResponseHeaders, time.Now()) {
		limit.Auth = record.AuthIndex
		store.Observe(limit)
	}
	if !coreusage.GenerateEnabled(record.Generate) {
		return
	}
	store.Add(rowFromRecord(at, record, internallogging.GetClientRequestMetadata(ctx).UserAgent))
}

func rowFromRecord(at time.Time, record coreusage.Record, userAgent string) Row {
	tokens := coreusage.EnsureTokenBreakdownForProvider(record.Detail, record.Provider, record.ExecutorType).TokenBreakdown
	row := Row{
		Key: Key{
			Hour:     at.Unix() - at.Unix()%3600,
			Provider: orUnknown(record.Provider),
			Auth:     record.AuthIndex,
			Model:    orUnknown(record.Model),
			Client:   clientName(userAgent),
		},
		Counts: Counts{
			Requests:   1,
			Input:      tokens.Input.UncachedTokens + tokens.UnclassifiedTokens,
			CacheRead:  tokens.Input.CacheReadTokens,
			CacheWrite: tokens.Input.CacheWriteTokens,
			Output:     tokens.Output.TotalTokens,
			Reasoning:  tokens.Output.ReasoningTokens,
		},
	}
	row.PromptOver = promptOver(row.Input + row.CacheRead + row.CacheWrite)
	if long := record.Detail.CacheCreation1hTokens; long != nil {
		row.CacheWriteLong = min(max(*long, 0), row.CacheWrite)
	}
	if record.Failed {
		// Whoever stops a request does not want to read about an error.
		if record.Fail.StatusCode != clienterror.StatusClientClosedRequest {
			row.Failed = 1
		}
	} else if record.Stream && record.TTFT > 0 && record.Latency > record.TTFT {
		// A response sent in one piece has its first byte only when it is finished.
		row.FirstCount = 1
		row.FirstMs = record.TTFT.Milliseconds()
		row.FirstOutput = tokens.Output.TotalTokens
		row.StreamMs = (record.Latency - record.TTFT).Milliseconds()
	}
	return row
}

// promptSizes are the prompt lengths from which providers charge more, ascending.
var promptSizes = [...]int64{100_000, 200_000, 272_000, 512_000}

func promptOver(tokens int64) int64 {
	var over int64
	for _, size := range promptSizes {
		if tokens > size {
			over = size
		}
	}
	return over
}

func orUnknown(value string) string {
	if value = strings.TrimSpace(value); value == "" {
		return "unknown"
	}
	return value
}

// clientName keeps the program name of a user agent, without version or system.
func clientName(userAgent string) string {
	name, _, _ := strings.Cut(userAgent, "/")
	name = strings.TrimSpace(name)
	if len(name) > 40 {
		name = strings.ToValidUTF8(name[:40], "")
	}
	return name
}

func limitsFromHeaders(headers http.Header, now time.Time) []Limit {
	var limits []Limit
	add := func(periodHours int64, usedPercent float64, resetAt int64) {
		if periodHours <= 0 || math.IsNaN(usedPercent) || usedPercent < 0 {
			return
		}
		limits = append(limits, Limit{
			At:          now.Unix(),
			PeriodHours: periodHours,
			UsedPercent: math.Min(100, math.Round(usedPercent*10)/10),
			ResetAt:     resetAt,
		})
	}

	for name, hours := range map[string]int64{"5h": 5, "7d": 168} {
		prefix := "Anthropic-Ratelimit-Unified-" + name + "-"
		if used, err := strconv.ParseFloat(headers.Get(prefix+"Utilization"), 64); err == nil {
			reset, _ := strconv.ParseInt(headers.Get(prefix+"Reset"), 10, 64)
			add(hours, used*100, reset)
		}
	}
	for _, name := range []string{"Primary", "Secondary"} {
		prefix := "X-Codex-" + name + "-"
		used, err := strconv.ParseFloat(headers.Get(prefix+"Used-Percent"), 64)
		if err != nil {
			continue
		}
		minutes, _ := strconv.ParseInt(headers.Get(prefix+"Window-Minutes"), 10, 64)
		reset, _ := strconv.ParseInt(headers.Get(prefix+"Reset-At"), 10, 64)
		if after, errAfter := strconv.ParseInt(headers.Get(prefix+"Reset-After-Seconds"), 10, 64); reset == 0 && errAfter == nil {
			reset = now.Unix() + after
		}
		add(int64(math.Round(float64(minutes)/60)), used, reset)
	}
	return limits
}
