package shared

import (
	"net/http"
	"testing"

	"cdn.pellerex.com/golang/testing/acceptance"
)

// The app's sample route. It is in shared, so it runs in both sets: one light request that creates
// nothing, so it is safe against the live app, and true wherever the app runs.
func TestSampleRoute_AnswersWithItsMessage(t *testing.T) {
	t.Log("Asking the sample route for its message")
	reply, err := acceptance.NewClient(t).Get("v1/hello")

	if err != nil {
		t.Fatal(err)
	}

	if reply.Status != http.StatusOK {
		t.Fatalf("the sample route answered %d", reply.Status)
	}

	var hello struct{ Message, Version string }

	if err := reply.JSON(&hello); err != nil {
		t.Fatal(err)
	}

	if hello.Message != "Hello from RepoUniqueNormalisedIdentifier!" || hello.Version != "v1" {
		t.Errorf("the sample route answered %+v", hello)
	}
}
