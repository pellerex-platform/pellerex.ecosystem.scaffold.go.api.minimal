package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"RepoUniqueNormalisedIdentifier/databasecheck"

	"github.com/gin-gonic/gin"
)

// standInDatabaseCheck answers every ask with the reach it was given.
type standInDatabaseCheck struct {
	reach databasecheck.Reach
}

func (check standInDatabaseCheck) Test(context.Context) databasecheck.Reach {
	return check.reach
}

// The database address answers one word, the same in all five API templates, and
// a status the move job reads: 503 only when the database is not reached.
func TestDatabaseAddressAnswersOneWordWithItsStatus(t *testing.T) {
	cases := []struct {
		reach  databasecheck.Reach
		status int
		body   string
	}{
		{reach: databasecheck.Reached, status: http.StatusOK, body: `{"database":"reached"}`},
		{reach: databasecheck.NotReached, status: http.StatusServiceUnavailable, body: `{"database":"not-reached"}`},
		{reach: databasecheck.NoDatabase, status: http.StatusOK, body: `{"database":"none"}`},
	}

	for _, testCase := range cases {
		t.Run(string(testCase.reach), func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			router := gin.New()
			router.GET("/health/database", DatabaseHealthCheck(standInDatabaseCheck{reach: testCase.reach}))

			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/health/database", nil))

			if response.Code != testCase.status || response.Body.String() != testCase.body {
				t.Errorf("expected %d %s, got %d %s", testCase.status, testCase.body, response.Code, response.Body.String())
			}
			if contentType := response.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
				t.Errorf("answered as %q, expected JSON", contentType)
			}
		})
	}
}
