package management

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/usagehistory"
)

const maxUsageHistorySpan = 400 * 24 * time.Hour

// GetUsageHistory returns hourly usage totals and limit readings between the
// Unix times "from" and "to", and "since", the first recorded hour. "to"
// defaults to now, "from" to a week before it.
func (h *Handler) GetUsageHistory(c *gin.Context) {
	store := usagehistory.Current()
	if store == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "usage history is off"})
		return
	}
	to, okTo := unixQuery(c, "to", time.Now().Add(time.Second))
	from, okFrom := unixQuery(c, "from", to.AddDate(0, 0, -7))
	if !okTo || !okFrom || !from.Before(to) || to.Sub(from) > maxUsageHistorySpan {
		c.JSON(http.StatusBadRequest, gin.H{"error": "from and to must be unix seconds at most 400 days apart"})
		return
	}
	rows, limits, err := store.Query(from, to)
	since, errSince := store.Since()
	if err = errors.Join(err, errSince); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"rows": rows, "limits": limits, "since": since})
}

func unixQuery(c *gin.Context, name string, fallback time.Time) (time.Time, bool) {
	raw := c.Query(name)
	if raw == "" {
		return fallback, true
	}
	seconds, err := strconv.ParseInt(raw, 10, 64)
	return time.Unix(seconds, 0), err == nil && seconds >= 0
}
