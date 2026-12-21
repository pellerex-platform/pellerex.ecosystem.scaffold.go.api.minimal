package handlers

import (
	"context"
	"net/http"

	"RepoUniqueNormalisedIdentifier/databasecheck"

	"github.com/gin-gonic/gin"
)

// DatabaseCheckResponse is the database address's answer, one word:
// {"database": "reached"}, {"database": "not-reached"} or {"database": "none"}.
// It never holds why a check failed, a server name, a database name or the
// connection string: the reason goes to the check's log line only.
type DatabaseCheckResponse struct {
	Database databasecheck.Reach `json:"database"`
}

// databaseCheck is what the database address answers from: the app's
// databasecheck.Check, built in main, or a stand-in in this package's tests.
type databaseCheck interface {
	Test(ctx context.Context) databasecheck.Reach
}

// DatabaseHealthCheck handles the database check, which Pellerex's move job asks
// before it moves the app's compute to its other cloud
// @Summary Database check
// @Description Whether the app reaches the database its connection string names, with one read-only query given 5 seconds. Not part of startup, live or ready.
// @Tags Health
// @Produce json
// @Success 200 {object} DatabaseCheckResponse "reached, or none when the app has no connection string"
// @Failure 503 {object} DatabaseCheckResponse "not-reached"
// @Router /health/database [get]
func DatabaseHealthCheck(check databaseCheck) gin.HandlerFunc {
	return func(c *gin.Context) {
		reach := check.Test(c.Request.Context())
		if reach == databasecheck.NotReached {
			c.JSON(http.StatusServiceUnavailable, DatabaseCheckResponse{Database: reach})
			return
		}
		c.JSON(http.StatusOK, DatabaseCheckResponse{Database: reach})
	}
}
