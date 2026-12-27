package release

import (
	"net/http"
	"testing"

	"cdn.pellerex.com/golang/testing/acceptance"
)

const correlationIDHeader = "X-Correlation-Id"

// A caller's correlation id, which ties every log line of its request together. Release only: it
// guards the path a deployed caller's request takes, through the platform's gateway to the app and
// back, so a support engineer can find a call in the logs by the id its caller holds. On a local
// copy there is no gateway, and the sample route's test already covers the app.
func TestCorrelationID_ComesBackOnTheReply_WhenTheCallerSendsOne(t *testing.T) {
	// The id is named like a record the run creates, so the app's logs show the run's id.
	correlationID := acceptance.NameRecord(t, "cid")
	t.Logf("Calling the sample route as %s", correlationID)
	reply, err := acceptance.NewClient(t).Get("v1/hello", acceptance.WithHeader(correlationIDHeader, correlationID))

	if err != nil {
		t.Fatal(err)
	}

	if reply.Status != http.StatusOK {
		t.Errorf("the sample route answered %d", reply.Status)
	}

	if came := reply.Header.Get(correlationIDHeader); came != correlationID {
		t.Errorf("the reply carries the correlation id %q, not %q", came, correlationID)
	}
}
