package acceptance

import (
	"net/http"
	"testing"

	"cdn.pellerex.com/golang/testing/acceptance"
)

// The health routes the platform asks to know the app has started, is alive and is ready. Acceptance
// only: the platform's probes reach a deployed app directly, while a request through the platform's
// gateway to a health route gets the gateway's own answer. So these routes can be tested only where
// the tests reach the app directly, on a local copy.
func TestApp_AnswersHealthy_OnItsThreeHealthRoutes(t *testing.T) {
	client := acceptance.NewClient(t)

	for _, route := range []string{"health/startup", "health/live", "health/ready"} {
		t.Logf("Asking %s whether the app is healthy", route)
		reply, err := client.Get(route)

		if err != nil {
			t.Fatal(err)
		}

		if reply.Status != http.StatusOK || reply.Text() != "Healthy" {
			t.Errorf("%s answered %d and %q", route, reply.Status, reply.Text())
		}
	}
}
