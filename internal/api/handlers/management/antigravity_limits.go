package management

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	log "github.com/sirupsen/logrus"
)

const (
	antigravityLimitsTimeout = 20 * time.Second
	// antigravityLimitsMaxAge keeps several open panels from starting the CLI again and again.
	antigravityLimitsMaxAge = time.Minute
	// antigravityLimitsRetryAfter is short, so that signing in again shows soon.
	antigravityLimitsRetryAfter = 5 * time.Second
)

var errAntigravityCLIMissing = errors.New("the Antigravity CLI is not installed")

// antigravityLimitGroup and antigravityLimitBucket use the field names of
// Google's own quota summary, which the panel already reads.
type antigravityLimitGroup struct {
	DisplayName string                   `json:"displayName"`
	Description string                   `json:"description,omitempty"`
	Buckets     []antigravityLimitBucket `json:"buckets"`
}

type antigravityLimitBucket struct {
	BucketID          string  `json:"bucketId"`
	DisplayName       string  `json:"displayName"`
	Description       string  `json:"description,omitempty"`
	Window            string  `json:"window,omitempty"`
	RemainingFraction float64 `json:"remainingFraction"`
	ResetTime         string  `json:"resetTime,omitempty"`
}

// antigravityLimits reads the limits of the Google account that is signed in to
// the Antigravity CLI on this machine. The CLI does the request itself: the
// proxy neither sees that login nor sends anything to Google.
type antigravityLimits struct {
	find func() (string, error)
	run  func(ctx context.Context, bin string) ([]byte, error)

	mu     sync.Mutex
	readAt time.Time
	groups []antigravityLimitGroup
	err    error
}

var localAntigravityLimits = &antigravityLimits{find: findAntigravityCLI, run: runAntigravityUsage}

// GetLimitSources lists the accounts whose limits can be shown although the
// proxy does not use them.
func (h *Handler) GetLimitSources(c *gin.Context) {
	sources := []string{}
	if _, err := localAntigravityLimits.find(); err == nil {
		sources = append(sources, "antigravity")
	}
	c.JSON(http.StatusOK, gin.H{"sources": sources})
}

// GetAntigravityLimits returns the limits of the local Antigravity CLI's account.
func (h *Handler) GetAntigravityLimits(c *gin.Context) {
	groups, err := localAntigravityLimits.read()
	switch {
	case errors.Is(err, errAntigravityCLIMissing):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
	case err != nil:
		log.WithError(err).Warn("management: reading the Antigravity limits failed")
		c.JSON(http.StatusBadGateway, gin.H{"error": "the Antigravity CLI did not report its limits"})
	default:
		c.JSON(http.StatusOK, gin.H{"groups": groups})
	}
}

// read runs the CLI at most once per antigravityLimitsMaxAge, or
// antigravityLimitsRetryAfter once it failed.
// Callers that arrive meanwhile wait for the same answer, so the run does not
// depend on any single request.
func (l *antigravityLimits) read() ([]antigravityLimitGroup, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	bin, err := l.find()
	if err != nil {
		return nil, err
	}
	maxAge := antigravityLimitsMaxAge
	if l.err != nil {
		maxAge = antigravityLimitsRetryAfter
	}
	if !l.readAt.IsZero() && time.Since(l.readAt) < maxAge {
		return l.groups, l.err
	}
	ctx, cancel := context.WithTimeout(context.Background(), antigravityLimitsTimeout)
	defer cancel()
	output, err := l.run(ctx, bin)
	if err == nil {
		l.groups, l.err = parseAntigravityUsage(output)
	} else {
		l.groups, l.err = nil, err
	}
	l.readAt = time.Now()
	return l.groups, l.err
}

// findAntigravityCLI also looks where the official installer puts the CLI,
// because a launchd or systemd service does not have that folder in its PATH.
func findAntigravityCLI() (string, error) {
	if bin, err := exec.LookPath("agy"); err == nil {
		return bin, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		if bin, errLook := exec.LookPath(filepath.Join(home, ".local", "bin", "agy")); errLook == nil {
			return bin, nil
		}
	}
	return "", errAntigravityCLIMissing
}

func runAntigravityUsage(ctx context.Context, bin string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, "usage", "--json")
	cmd.Dir = os.TempDir()
	cmd.Env = antigravityCLIEnv(os.LookupEnv)
	// Do not wait for grandchildren that keep the pipe open after a timeout.
	cmd.WaitDelay = time.Second
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("run agy usage: %w", errors.Join(err, ctx.Err()))
	}
	return stdout.Bytes(), nil
}

// antigravityCLIEnv passes on only what the CLI needs to find its own login.
// The proxy's environment can hold keys from a .env file.
func antigravityCLIEnv(lookup func(string) (string, bool)) []string {
	var env []string
	for _, name := range []string{
		"HOME", "USER", "LOGNAME", "PATH", "TMPDIR", "LANG",
		"USERPROFILE", "APPDATA", "LOCALAPPDATA", "SYSTEMROOT", "TEMP", "TMP",
		"XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
		"HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy",
	} {
		if value, ok := lookup(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func parseAntigravityUsage(output []byte) ([]antigravityLimitGroup, error) {
	var report struct {
		Status  string `json:"status"`
		Command struct {
			Data struct {
				Groups []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
					Buckets     []struct {
						ID                string   `json:"id"`
						Name              string   `json:"name"`
						Description       string   `json:"description"`
						Window            string   `json:"window"`
						Disabled          bool     `json:"disabled"`
						RemainingFraction *float64 `json:"remaining_fraction"`
						ResetTime         string   `json:"reset_time"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if err := json.Unmarshal(output, &report); err != nil {
		return nil, fmt.Errorf("parse agy usage: %w", err)
	}
	if report.Status != "SUCCESS" {
		return nil, fmt.Errorf("agy usage reported status %q", report.Status)
	}
	var groups []antigravityLimitGroup
	for _, group := range report.Command.Data.Groups {
		var buckets []antigravityLimitBucket
		for _, bucket := range group.Buckets {
			// A disabled window does not apply right now, yet reports itself as full.
			if bucket.Disabled || bucket.RemainingFraction == nil {
				continue
			}
			buckets = append(buckets, antigravityLimitBucket{
				BucketID:          bucket.ID,
				DisplayName:       bucket.Name,
				Description:       bucket.Description,
				Window:            bucket.Window,
				RemainingFraction: *bucket.RemainingFraction,
				ResetTime:         bucket.ResetTime,
			})
		}
		if len(buckets) > 0 {
			groups = append(groups, antigravityLimitGroup{DisplayName: group.Name, Description: group.Description, Buckets: buckets})
		}
	}
	if len(groups) == 0 {
		return nil, errors.New("agy usage reported no limits")
	}
	return groups, nil
}
