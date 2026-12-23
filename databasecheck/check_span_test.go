package databasecheck

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// recordingProvider returns a tracer provider that keeps every span it ends, as the
// node collector's provider would send them.
func recordingProvider(t *testing.T) (*sdktrace.TracerProvider, *tracetest.SpanRecorder) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	return provider, recorder
}

// onlySpan returns the one span a single ask recorded.
func onlySpan(t *testing.T, recorder *tracetest.SpanRecorder) sdktrace.ReadOnlySpan {
	t.Helper()
	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("expected one span per ask, got %d", len(spans))
	}
	return spans[0]
}

// spanText is every attribute, status and event of a span as text, to look for what
// it must never hold.
func spanText(span sdktrace.ReadOnlySpan) string {
	return fmt.Sprint(span.Name(), span.Attributes(), span.Status(), span.Events())
}

// The check's query is one client span of the call that asked, named by its
// operation, with what the dependency map reads to draw the app's edge to its
// database: SQL Server, the server, its port and the database. Never the user or the
// password.
func TestTheQueryIsAClientSpanNamingItsDatabase_WhenTheShardNamesANodeCollector(t *testing.T) {
	provider, recorder := recordingProvider(t)
	settings, err := readSettings(connectionStringFor("tezt-orders-server.example:1433"), checkTimeLimit)
	if err != nil {
		t.Fatalf("cannot read the test connection string: %v", err)
	}
	check, _ := newStandInCheck(&standInDatabase{})
	check.tracer = provider.Tracer(tracerName)
	check.databaseAttributes = describeDatabase(settings)

	askingContext, asking := provider.Tracer("tezt").Start(context.Background(), "GET /health/database")
	if reach := check.Test(askingContext); reach != Reached {
		t.Fatalf("expected %q, got %q", Reached, reach)
	}
	asking.End()

	var query sdktrace.ReadOnlySpan
	for _, span := range recorder.Ended() {
		if span.Name() == "SELECT" {
			query = span
		}
	}
	if query == nil {
		t.Fatal("the query recorded no span named SELECT")
	}
	if query.SpanKind() != trace.SpanKindClient {
		t.Errorf("the query's span is a %s span, expected a client span", query.SpanKind())
	}
	if query.Parent().SpanID() != asking.SpanContext().SpanID() {
		t.Error("the query's span is not a child of the call that asked")
	}

	expected := map[attribute.Key]string{
		"db.system.name":    "microsoft.sql_server",
		"server.address":    "tezt-orders-server.example",
		"server.port":       "1433",
		"db.namespace":      "tezt-orders",
		"db.operation.name": "SELECT",
	}
	found := map[attribute.Key]string{}
	for _, pair := range query.Attributes() {
		found[pair.Key] = pair.Value.Emit()
	}
	for key, value := range expected {
		if found[key] != value {
			t.Errorf("the query's span has %s %q, expected %q", key, found[key], value)
		}
	}
	if query.Status().Code == codes.Error {
		t.Errorf("a query that was answered has a failed span: %v", query.Status())
	}
	if text := spanText(query); strings.Contains(text, "tezt-user") || strings.Contains(text, testPassword) {
		t.Errorf("the query's span holds the user or the password: %s", text)
	}
}

// A query that fails has a failed span saying why in the failure's code alone, as the
// check's log line does: the driver's text names the server's address, and SQL
// Server's can name the user, so the span records no error text and no event.
func TestAFailedQuerysSpanGivesOnlyTheFailuresCode_WhenTheShardNamesANodeCollector(t *testing.T) {
	provider, recorder := recordingProvider(t)
	logger, _ := newTestLogger()
	connectionString := connectionStringFor(refusingAddress(t))

	if reach := New(connectionString, logger, provider).Test(context.Background()); reach != NotReached {
		t.Fatalf("expected %q, got %q", NotReached, reach)
	}

	span := onlySpan(t, recorder)
	if span.Status().Code != codes.Error || span.Status().Description != "ECONNREFUSED" {
		t.Errorf("the failed query's span has the status %v, expected an error with ECONNREFUSED alone", span.Status())
	}
	errorType := ""
	for _, pair := range span.Attributes() {
		if pair.Key == "error.type" {
			errorType = pair.Value.AsString()
		}
	}
	if errorType != "ECONNREFUSED" {
		t.Errorf("the failed query's span has the error type %q, expected ECONNREFUSED", errorType)
	}
	if len(span.Events()) != 0 {
		t.Errorf("the failed query's span records events, which would hold the driver's text: %v", span.Events())
	}
	if text := spanText(span); strings.Contains(text, "tezt-user") || strings.Contains(text, testPassword) || strings.Contains(text, connectionString) {
		t.Errorf("the failed query's span holds the user, the password or the connection string: %s", text)
	}
}

// A query the database does not answer in time has a failed span that says timeout.
// The span ends once the driver gives up the attempt, soon after the check answered.
func TestAQueryThatDoesNotAnswerInTimeHasASpanSayingTimeout_WhenTheShardNamesANodeCollector(t *testing.T) {
	provider, recorder := recordingProvider(t)
	logger, _ := newTestLogger()
	server := newSilentServer(t)
	check := newCheck(connectionStringFor(server.listener.Addr().String()), logger, provider, 200*time.Millisecond)

	if reach := check.Test(context.Background()); reach != NotReached {
		t.Fatalf("expected %q, got %q", NotReached, reach)
	}

	deadline := time.Now().Add(2 * time.Second)
	for len(recorder.Ended()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the span of the attempt the check gave up on never ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
	span := onlySpan(t, recorder)
	if span.Status().Code != codes.Error || span.Status().Description != queryTimedOut {
		t.Errorf("the span of a query not answered in time has the status %v, expected an error with %s", span.Status(), queryTimedOut)
	}
}
