package usagehistory

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/clienterror"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

var day = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

func open(t *testing.T, dir string) *Store {
	t.Helper()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func row(at time.Time, model string, input int64) Row {
	return Row{Key{Hour: at.Unix(), Provider: "claude", Model: model}, Counts{Requests: 1, Input: input}}
}

func query(t *testing.T, store *Store, from, to time.Time) ([]Row, []Limit) {
	t.Helper()
	rows, limits, err := store.Query(from, to)
	if err != nil {
		t.Fatal(err)
	}
	return rows, limits
}

// During a takeover the old and the new process write the same month.
func TestTwoWritersAddUp(t *testing.T) {
	dir := t.TempDir()
	old, next := open(t, dir), open(t, dir)
	for range 2 {
		old.Add(row(day, "a", 10))
		next.Add(row(day, "a", 5))
		if err := old.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := old.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	for name, store := range map[string]*Store{"writer with unflushed data": next, "restarted": nil} {
		if store == nil {
			if err := next.Close(); err != nil {
				t.Fatal(err)
			}
			store = open(t, dir)
		}
		rows, _ := query(t, store, day, day.Add(time.Hour))
		if len(rows) != 1 || rows[0].Requests != 4 || rows[0].Input != 30 {
			t.Fatalf("%s: got %+v, want 4 requests with 30 tokens", name, rows)
		}
	}
}

func TestQueryRangeSpansMonths(t *testing.T) {
	store := open(t, t.TempDir())
	december := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{december.Add(-2 * time.Hour), december.Add(-time.Hour), december, december.Add(time.Hour)} {
		store.Add(row(at, "a", 1))
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	rows, _ := query(t, store, december.Add(-time.Hour), december.Add(time.Hour))
	if len(rows) != 2 || rows[0].Hour != december.Add(-time.Hour).Unix() || rows[1].Hour != december.Unix() {
		t.Fatalf("got %+v, want the hours around the month change", rows)
	}
}

func TestSince(t *testing.T) {
	store := open(t, t.TempDir())
	since := func(want int64) {
		t.Helper()
		if got, err := store.Since(); err != nil || got != want {
			t.Fatalf("Since() = %d, %v, want %d", got, err, want)
		}
	}
	since(0)
	december := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	november := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	store.Add(row(december, "opus", 1))
	since(december.Unix())
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	store.Add(row(november, "opus", 1))
	since(november.Unix())
}

func TestUnfinishedAndDamagedLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage-2026-12.jsonl")
	first := `{"use":{"h":` + "1797933600" + `,"p":"claude","m":"a","n":1}}`
	if err := os.WriteFile(path, []byte("{broken\n"+first+"\n"+first[:20]), 0o600); err != nil {
		t.Fatal(err)
	}
	store := open(t, dir)
	at := time.Unix(1797933600, 0)
	if rows, _ := query(t, store, at, at.Add(time.Hour)); len(rows) != 1 || rows[0].Requests != 1 {
		t.Fatalf("got %+v, want only the finished line", rows)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString(first[20:] + "\n")
	if err = errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
	if rows, _ := query(t, store, at, at.Add(time.Hour)); rows[0].Requests != 2 {
		t.Fatalf("got %+v, want the line once it is finished", rows)
	}
}

func TestLineOfAKilledWriterSwallowsNoOther(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	if err := os.WriteFile(store.path("2026-12"), []byte(`{"use":{"h":17`), 0o600); err != nil {
		t.Fatal(err)
	}
	store.Add(row(day, "a", 3))
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	if rows, _ := query(t, store, day, day.Add(time.Hour)); len(rows) != 1 || rows[0].Input != 3 {
		t.Fatalf("got %+v, want the flushed row", rows)
	}
}

func TestCompactKeepsTotals(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	other := open(t, dir)
	for range 20 {
		store.Add(row(day, "a", 3))
		if err := store.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := query(t, other, day, day.Add(time.Hour))
	path := store.path("2026-12")
	full, _ := os.Stat(path)

	store.compact(day)
	if same, _ := os.Stat(path); same.Size() != full.Size() {
		t.Fatal("compacted the running month")
	}
	store.compact(time.Now().Add(1000 * 24 * time.Hour))
	if small, _ := os.Stat(path); small.Size() >= full.Size()/2 {
		t.Fatalf("size %d, want far less than %d", small.Size(), full.Size())
	}
	for _, s := range []*Store{store, other} {
		if after, _ := query(t, s, day, day.Add(time.Hour)); !reflect.DeepEqual(before, after) {
			t.Fatalf("got %+v, want %+v", after, before)
		}
	}
}

func TestLatestLimitPerHalfHour(t *testing.T) {
	store := open(t, t.TempDir())
	for minute, used := range map[int]float64{0: 10, 29: 12, 31: 13} {
		store.Observe(Limit{At: day.Add(time.Duration(minute) * time.Minute).Unix(), Auth: "x", PeriodHours: 5, UsedPercent: used})
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	_, limits := query(t, store, day, day.Add(time.Hour))
	if len(limits) != 2 || limits[0].UsedPercent != 12 || limits[1].UsedPercent != 13 {
		t.Fatalf("got %+v, want the last reading of each half hour", limits)
	}
}

func TestRecorder(t *testing.T) {
	dir := t.TempDir()
	Start(dir)
	t.Cleanup(Stop)
	long := int64(30)
	headers := http.Header{}
	headers.Set("anthropic-ratelimit-unified-7d-utilization", "0.456")
	headers.Set("anthropic-ratelimit-unified-7d-reset", "1798365600")
	record := coreusage.Record{
		Provider: "claude", Model: "claude-opus-5-6", AuthIndex: "x", APIKey: "secret-key", Source: "someone@example.com",
		RequestedAt: time.Now(), Stream: true, Latency: 5 * time.Second, TTFT: time.Second, ResponseHeaders: headers,
		Detail: coreusage.Detail{InputTokens: 100, OutputTokens: 40, CacheReadTokens: 900, CacheCreationTokens: 50, CacheCreation1hTokens: &long},
	}
	recorder{}.HandleUsage(context.Background(), record)
	record.Failed, record.Detail, record.ResponseHeaders = true, coreusage.Detail{}, nil
	recorder{}.HandleUsage(context.Background(), record)
	record.Fail.StatusCode = clienterror.StatusClientClosedRequest
	recorder{}.HandleUsage(context.Background(), record)
	// Counts as a request, but says nothing about the speed.
	record.Failed, record.Stream = false, false
	recorder{}.HandleUsage(context.Background(), record)

	rows, limits := query(t, Current(), time.Now().Add(-2*time.Hour), time.Now().Add(time.Minute))
	want := Counts{Requests: 4, Failed: 1, Input: 100, CacheRead: 900, CacheWrite: 50, CacheWriteLong: 30, Output: 40, FirstMs: 1000, FirstCount: 1, FirstOutput: 40, StreamMs: 4000}
	if len(rows) != 1 || rows[0].Counts != want {
		t.Fatalf("got %+v, want %+v", rows, want)
	}
	if len(limits) != 1 || limits[0].UsedPercent != 45.6 || limits[0].PeriodHours != 168 || limits[0].ResetAt != 1798365600 {
		t.Fatalf("got limits %+v", limits)
	}
	Stop()
	files, _ := filepath.Glob(filepath.Join(dir, "usage-history", "*.jsonl"))
	if len(files) == 0 {
		t.Fatal("nothing was written on stop")
	}
	for _, file := range files {
		data, _ := os.ReadFile(file)
		if strings.Contains(string(data), "secret-key") || strings.Contains(string(data), "someone@") {
			t.Fatalf("stored a key or an address: %s", data)
		}
	}
}

// Some providers charge the whole request more once its prompt is long.
func TestLongPromptsKeepTheirOwnRow(t *testing.T) {
	store := open(t, t.TempDir())
	for _, detail := range []coreusage.Detail{
		{InputTokens: 1000, CacheReadTokens: 99_000, OutputTokens: 5000},
		{InputTokens: 1001, CacheReadTokens: 90_000, CacheCreationTokens: 9000},
		{InputTokens: 600_000},
	} {
		record := coreusage.Record{Provider: "claude", Model: "claude-haiku-5-5", Detail: detail}
		store.Add(rowFromRecord(day, record, ""))
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	rows, _ := query(t, store, day, day.Add(time.Hour))
	if len(rows) != 3 {
		t.Fatalf("got %+v, want three rows", rows)
	}
	for i, want := range []int64{0, 100_000, 512_000} {
		if rows[i].PromptOver != want || rows[i].Requests != 1 {
			t.Fatalf("row %d: got %+v, want over %d", i, rows[i], want)
		}
	}
}

func TestCodexLimits(t *testing.T) {
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "17")
	headers.Set("x-codex-primary-window-minutes", "43200")
	headers.Set("x-codex-primary-reset-after-seconds", "60")
	limits := limitsFromHeaders(headers, day)
	want := []Limit{{At: day.Unix(), PeriodHours: 720, UsedPercent: 17, ResetAt: day.Unix() + 60}}
	if !reflect.DeepEqual(limits, want) {
		t.Fatalf("got %+v, want %+v", limits, want)
	}
}

func TestClientName(t *testing.T) {
	for agent, want := range map[string]string{
		"claude-cli/2.1.0 (external, cli)": "claude-cli",
		"T3 Code/0.179.0 (Mac OS)":         "T3 Code",
		"":                                 "",
		strings.Repeat("ä", 40):            strings.Repeat("ä", 20),
	} {
		if got := clientName(agent); got != want {
			t.Errorf("clientName(%q) = %q, want %q", agent, got, want)
		}
	}
}
