// Package usagehistory keeps hourly usage totals and limit readings on disk, so
// the control panel can show trends across restarts.
//
// Each month is one append-only JSONL file that several processes may write at
// once: during a takeover the old process still finishes its requests while the
// new one serves. Every flush appends the increments since the last one, and
// readers add them up. Lines hold counts, model names and client names, but no
// prompts, keys, addresses or account names.
package usagehistory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

const (
	flushInterval   = 5 * time.Minute
	compactInterval = 24 * time.Hour
	// A closed month is rewritten only when no process can still append to it.
	compactAfter = 48 * time.Hour
	filePrefix   = "usage-"
	fileSuffix   = ".jsonl"
	limitStep    = int64(30 * 60)
)

// Key names one hourly total. Hour is the Unix time at which the hour starts.
type Key struct {
	Hour     int64  `json:"h"`
	Provider string `json:"p"`
	Auth     string `json:"a,omitempty"`
	Model    string `json:"m"`
	Client   string `json:"c,omitempty"`
	// PromptOver is the largest of promptSizes that each prompt exceeded, or 0.
	// Providers charge the whole request more from some of these sizes on.
	PromptOver int64 `json:"l,omitempty"`
}

// Counts are additive. The input buckets do not overlap; Output includes
// Reasoning, and CacheWrite includes CacheWriteLong, the entries kept for an hour.
type Counts struct {
	Requests       int64 `json:"n"`
	Failed         int64 `json:"f,omitempty"`
	Input          int64 `json:"i,omitempty"`
	CacheRead      int64 `json:"r,omitempty"`
	CacheWrite     int64 `json:"w,omitempty"`
	CacheWriteLong int64 `json:"wl,omitempty"`
	Output         int64 `json:"o,omitempty"`
	Reasoning      int64 `json:"t,omitempty"`
	// First-token wait of FirstCount streamed requests, and the time their
	// FirstOutput tokens took after it.
	FirstMs     int64 `json:"fm,omitempty"`
	FirstCount  int64 `json:"fn,omitempty"`
	FirstOutput int64 `json:"fo,omitempty"`
	StreamMs    int64 `json:"sm,omitempty"`
}

func (c *Counts) add(d Counts) {
	c.Requests += d.Requests
	c.Failed += d.Failed
	c.Input += d.Input
	c.CacheRead += d.CacheRead
	c.CacheWrite += d.CacheWrite
	c.CacheWriteLong += d.CacheWriteLong
	c.Output += d.Output
	c.Reasoning += d.Reasoning
	c.FirstMs += d.FirstMs
	c.FirstCount += d.FirstCount
	c.FirstOutput += d.FirstOutput
	c.StreamMs += d.StreamMs
}

// Row is one hourly total.
type Row struct {
	Key
	Counts
}

// Limit is a limit reading that an upstream sent along with a response.
type Limit struct {
	At          int64   `json:"at"`
	Auth        string  `json:"a"`
	PeriodHours int64   `json:"ph"`
	UsedPercent float64 `json:"u"`
	ResetAt     int64   `json:"ra,omitempty"`
}

type limitKey struct {
	auth        string
	periodHours int64
	slot        int64
}

func (l Limit) key() limitKey { return limitKey{l.Auth, l.PeriodHours, l.At / limitStep} }

type line struct {
	Row   *Row   `json:"use,omitempty"`
	Limit *Limit `json:"lim,omitempty"`
}

type month struct {
	// The file and how much of it is read already.
	file   os.FileInfo
	offset int64
	rows   map[Key]Counts
	limits map[limitKey]Limit
}

func newMonth() *month {
	return &month{rows: map[Key]Counts{}, limits: map[limitKey]Limit{}}
}

func (m *month) apply(l line) {
	if l.Row != nil {
		counts := m.rows[l.Row.Key]
		counts.add(l.Row.Counts)
		m.rows[l.Row.Key] = counts
	}
	if l.Limit != nil {
		if known, ok := m.limits[l.Limit.key()]; !ok || l.Limit.At >= known.At {
			m.limits[l.Limit.key()] = *l.Limit
		}
	}
}

// Store collects totals in memory and appends them to the month files.
type Store struct {
	dir string

	mu      sync.Mutex
	pending map[string]*month
	months  map[string]*month

	stop chan struct{}
	done chan struct{}
	once sync.Once
}

// Open starts the periodic flush and the compaction of closed months.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{
		dir:     dir,
		pending: map[string]*month{},
		months:  map[string]*month{},
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	go s.run()
	return s, nil
}

func (s *Store) run() {
	defer close(s.done)
	s.compact(time.Now())
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	daily := time.NewTicker(compactInterval)
	defer daily.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			if err := s.Flush(); err != nil {
				log.Warnf("usage history: %v", err)
			}
		case <-daily.C:
			s.compact(time.Now())
		}
	}
}

// Close writes what is left. The store accepts no further data afterwards.
func (s *Store) Close() error {
	var err error
	s.once.Do(func() {
		close(s.stop)
		<-s.done
		err = s.Flush()
	})
	return err
}

func monthName(unix int64) string { return time.Unix(unix, 0).UTC().Format("2006-01") }

func (s *Store) path(name string) string { return filepath.Join(s.dir, filePrefix+name+fileSuffix) }

func (s *Store) pendingMonth(unix int64) *month {
	name := monthName(unix)
	m := s.pending[name]
	if m == nil {
		m = newMonth()
		s.pending[name] = m
	}
	return m
}

// Add counts one request.
func (s *Store) Add(row Row) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pendingMonth(row.Hour).apply(line{Row: &row})
}

// Observe stores a limit reading; the latest one in each half hour wins.
func (s *Store) Observe(limit Limit) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pendingMonth(limit.At).apply(line{Limit: &limit})
}

// Flush appends the increments since the last successful flush.
func (s *Store) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	for name, m := range s.pending {
		data, err := encode(m)
		if err == nil {
			err = appendFile(s.path(name), data)
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		delete(s.pending, name)
	}
	return errors.Join(errs...)
}

func encode(m *month) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	for key, counts := range m.rows {
		if err := encoder.Encode(line{Row: &Row{key, counts}}); err != nil {
			return nil, err
		}
	}
	for _, limit := range m.limits {
		if err := encoder.Encode(line{Limit: &limit}); err != nil {
			return nil, err
		}
	}
	return out.Bytes(), nil
}

// appendFile writes data in one call, or leaves the file as it was, so a failed
// flush can be repeated without counting anything twice. It first ends a line
// that a killed process left unfinished, which would swallow the next one.
func appendFile(path string, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if info, errStat := file.Stat(); errStat == nil && info.Size() > 0 {
		last := make([]byte, 1)
		if _, errRead := file.ReadAt(last, info.Size()-1); errRead == nil && last[0] != '\n' {
			data = append([]byte{'\n'}, data...)
		}
	}
	n, err := file.Write(data)
	if err != nil && n > 0 {
		if info, errStat := file.Stat(); errStat == nil {
			err = errors.Join(err, file.Truncate(info.Size()-int64(n)))
		}
	}
	return errors.Join(err, file.Close())
}

// refresh reads what any process appended since the last call.
func (s *Store) refresh(name string) (*month, error) {
	m := s.months[name]
	if m == nil {
		m = newMonth()
	}
	file, err := os.Open(s.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if m.file != nil && !os.SameFile(m.file, info) {
		// Another process compacted the month.
		m = newMonth()
	}
	m.file = info
	data, err := io.ReadAll(io.NewSectionReader(file, m.offset, info.Size()-m.offset))
	if err != nil {
		return nil, err
	}
	// A line without its end is still being written.
	data = data[:bytes.LastIndexByte(data, '\n')+1]
	for raw := range bytes.Lines(data) {
		var l line
		if errDecode := json.Unmarshal(raw, &l); errDecode != nil {
			log.Warnf("usage history: skipped a damaged line in %s", s.path(name))
			continue
		}
		m.apply(l)
	}
	m.offset += int64(len(data))
	s.months[name] = m
	return m, nil
}

// Query returns all totals and limit readings with from <= time < to, in order.
func (s *Store) Query(from, to time.Time) ([]Row, []Limit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	merged := newMonth()
	start, end := from.Unix(), to.Unix()
	take := func(m *month) {
		for key, counts := range m.rows {
			if key.Hour >= start && key.Hour < end {
				merged.apply(line{Row: &Row{key, counts}})
			}
		}
		for _, limit := range m.limits {
			if limit.At >= start && limit.At < end {
				merged.apply(line{Limit: &limit})
			}
		}
	}
	names, err := s.names()
	if err != nil {
		return nil, nil, err
	}
	first, last := monthName(start), monthName(end)
	for _, name := range names {
		if name < first || name > last {
			continue
		}
		m, errRefresh := s.refresh(name)
		if errRefresh != nil {
			return nil, nil, errRefresh
		}
		take(m)
	}
	for _, m := range s.pending {
		take(m)
	}

	rows := make([]Row, 0, len(merged.rows))
	for key, counts := range merged.rows {
		rows = append(rows, Row{key, counts})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Key.less(rows[j].Key) })
	limits := make([]Limit, 0, len(merged.limits))
	for _, limit := range merged.limits {
		limits = append(limits, limit)
	}
	sort.Slice(limits, func(i, j int) bool {
		a, b := limits[i], limits[j]
		if a.At != b.At {
			return a.At < b.At
		}
		if a.Auth != b.Auth {
			return a.Auth < b.Auth
		}
		return a.PeriodHours < b.PeriodHours
	})
	return rows, limits, nil
}

// Since returns the Unix time of the first recorded hour, or 0 without any.
func (s *Store) Since() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names, err := s.names()
	if err != nil {
		return 0, err
	}
	var since int64
	take := func(m *month) {
		for key := range m.rows {
			if since == 0 || key.Hour < since {
				since = key.Hour
			}
		}
	}
	// File names sort by month, so later files cannot start earlier.
	for _, name := range names {
		m, errRefresh := s.refresh(name)
		if errRefresh != nil {
			return 0, errRefresh
		}
		if take(m); since != 0 {
			break
		}
	}
	for _, m := range s.pending {
		take(m)
	}
	return since, nil
}

func (k Key) less(o Key) bool {
	if k.Hour != o.Hour {
		return k.Hour < o.Hour
	}
	for _, pair := range [][2]string{{k.Provider, o.Provider}, {k.Auth, o.Auth}, {k.Model, o.Model}, {k.Client, o.Client}} {
		if pair[0] != pair[1] {
			return pair[0] < pair[1]
		}
	}
	return k.PromptOver < o.PromptOver
}

func (s *Store) names() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		name, ok := strings.CutPrefix(entry.Name(), filePrefix)
		if name, ok2 := strings.CutSuffix(name, fileSuffix); ok && ok2 {
			names = append(names, name)
		}
	}
	return names, nil
}

// compact replaces the increments of closed months by their totals.
func (s *Store) compact(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names, err := s.names()
	if err != nil {
		log.Warnf("usage history: %v", err)
		return
	}
	for _, name := range names {
		info, errStat := os.Stat(s.path(name))
		if name >= monthName(now.Unix()) || errStat != nil || now.Sub(info.ModTime()) < compactAfter {
			continue
		}
		m, errRefresh := s.refresh(name)
		if errRefresh != nil {
			log.Warnf("usage history: %v", errRefresh)
			continue
		}
		data, errEncode := encode(m)
		if errEncode != nil || int64(len(data)) >= info.Size() {
			continue
		}
		temp := fmt.Sprintf("%s.%d.tmp", s.path(name), os.Getpid())
		if errWrite := errors.Join(os.WriteFile(temp, data, 0o600), os.Rename(temp, s.path(name))); errWrite != nil {
			log.Warnf("usage history: %v", errWrite)
			continue
		}
		// Read the new file from its start next time.
		delete(s.months, name)
	}
}
