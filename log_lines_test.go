package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"RepoUniqueNormalisedIdentifier/databasecheck"
	"RepoUniqueNormalisedIdentifier/observability"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	otelattribute "go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	tracev1 "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// requestOperation is the name the portal's Logs page finds and groups an app's records
// by. It is written out here on purpose, so a rename must fail a test.
const requestOperation = "RequestOperation"

// standInLineReceiver is the log line side of the stand-in node collector.
type standInLineReceiver struct {
	collectorlogs.UnimplementedLogsServiceServer
	collector *standInNodeCollector
}

func (receiver standInLineReceiver) Export(_ context.Context, batch *collectorlogs.ExportLogsServiceRequest) (*collectorlogs.ExportLogsServiceResponse, error) {
	receiver.collector.mu.Lock()
	defer receiver.collector.mu.Unlock()
	receiver.collector.lineBatches = append(receiver.collector.lineBatches, batch)
	if receiver.collector.refusesLines {
		return nil, status.Error(codes.InvalidArgument, "refused")
	}
	return &collectorlogs.ExportLogsServiceResponse{}, nil
}

// receivedLine is one log line the stand-in was sent, with its resource's attributes.
type receivedLine struct {
	*logsv1.LogRecord
	resource []*commonv1.KeyValue
}

func (line receivedLine) text() string { return line.Body.GetStringValue() }

// lines returns every log line it was sent.
func (collector *standInNodeCollector) lines() []receivedLine {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	return linesOf(collector.lineBatches...)
}

func linesOf(batches ...*collectorlogs.ExportLogsServiceRequest) []receivedLine {
	var lines []receivedLine
	for _, batch := range batches {
		for _, resourceLogs := range batch.ResourceLogs {
			for _, scopeLogs := range resourceLogs.ScopeLogs {
				for _, record := range scopeLogs.LogRecords {
					lines = append(lines, receivedLine{LogRecord: record, resource: resourceLogs.Resource.GetAttributes()})
				}
			}
		}
	}
	return lines
}

// onlyLine returns the one received line with the given text.
func onlyLine(t *testing.T, lines []receivedLine, text string) receivedLine {
	t.Helper()
	var found []receivedLine
	for _, line := range lines {
		if line.text() == text {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		t.Fatalf("expected the line %q once, it arrived %d times among %d lines", text, len(found), len(lines))
	}
	return found[0]
}

// hasAttributeNamed reports whether an attribute of that name is among the attributes.
func hasAttributeNamed(attributes []*commonv1.KeyValue, name string) bool {
	return slices.ContainsFunc(attributes, func(pair *commonv1.KeyValue) bool { return pair.Key == name })
}

// nameCollector points the app at the stand-in, as a shard that names its collector does.
func nameCollector(t *testing.T, collector *standInNodeCollector) {
	t.Helper()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+collector.address)
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")
}

// stopTelemetry stops the telemetry as a pod that stops does, which sends what it holds.
func stopTelemetry(t *testing.T, telemetry observability.Telemetry) {
	t.Helper()
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("the telemetry did not send what it held: %v", err)
	}
}

func call(router *gin.Engine, method string, address string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(method, address, nil))
	return recorder
}

// unreachableDatabase returns the connection string of a database nothing listens at, so
// a query fails at once and still makes its span.
func unreachableDatabase(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("cannot find a free local port: %v", err)
	}
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	listener.Close()
	return "Server=tcp:" + host + "," + port + ";Initial Catalog=tezt-orders;User ID=tezt-user;Password=tezt-password;Encrypt=True;Connection Timeout=30;"
}

// A line written in a request reaches the app's own store once, with its text, its level,
// its trace, the app's name and environment, and every name the Logs page reads. No line
// holds the query text of the address that was called.
func TestLinesOfARequest_ArriveOnceWithEveryNameTheLogsPageReads_WhenTheShardNamesACollector(t *testing.T) {
	collector := newStandInNodeCollector(t)
	nameCollector(t, collector)
	router, telemetry, _ := newAppWithTelemetry(t, "info")

	request := httptest.NewRequest(http.MethodGet, "/v1/hello?"+questionText, nil)
	request.Header.Set(correlationIDHeader, "order-42")
	router.ServeHTTP(httptest.NewRecorder(), request)
	stopTelemetry(t, telemetry)

	server := spanOfKind(t, collector.spans(), tracev1.Span_SPAN_KIND_SERVER).span
	lines := collector.lines()
	for _, text := range []string{"Hello endpoint accessed", "HTTP request"} {
		line := onlyLine(t, lines, text)
		if line.SeverityNumber != logsv1.SeverityNumber_SEVERITY_NUMBER_INFO || line.SeverityText != "INFO" {
			t.Errorf("the line %q arrived at the level %v %q, expected INFO", text, line.SeverityNumber, line.SeverityText)
		}
		if !bytes.Equal(line.TraceId, server.TraceId) || !bytes.Equal(line.SpanId, server.SpanId) {
			t.Errorf("the line %q carries the trace %x and span %x, its request has %x and %x", text, line.TraceId, line.SpanId, server.TraceId, server.SpanId)
		}
		for name, expected := range map[string]string{"service.name": serviceName, "deployment.environment": "staging"} {
			if value := stringAttribute(line.resource, name); value != expected {
				t.Errorf("the line %q came under the %s %q, expected %q", text, name, value, expected)
			}
		}
		for name, expected := range map[string]string{correlationIDAttribute: "order-42", requestOperation: "GET /v1/hello"} {
			if value := stringAttribute(line.Attributes, name); value != expected {
				t.Errorf("the line %q carries the %s %q, expected %q", text, name, value, expected)
			}
		}
		if everything := fmt.Sprint(line.Body, line.Attributes); strings.Contains(everything, questionText) {
			t.Errorf("the line %q holds query text: %s", text, everything)
		}
	}

	requestLine := onlyLine(t, lines, "HTTP request")
	for _, name := range []string{"RequestMethod", "RequestPath", "StatusCode", "Elapsed", "Environment", "UserAgent", "ClientIPAddress", "ClientPort", "Port", "MachineName"} {
		if !hasAttributeNamed(requestLine.Attributes, name) {
			t.Errorf("the request line does not carry %s, which the Logs page reads", name)
		}
	}
}

// The request's own span, its lines, and the spans of the calls it makes out, over HTTP
// and to the database, all carry the same name: the route, never the id it was called
// with. A span that is neither carries none.
func TestRequestItsLinesAndItsOutgoingCalls_CarryTheSameRouteAndNeverTheId_WhenTheAddressHoldsAnId(t *testing.T) {
	collector := newStandInNodeCollector(t)
	nameCollector(t, collector)
	router, telemetry, logger := newAppWithTelemetry(t, "info")
	called := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(called.Close)
	database := databasecheck.New(unreachableDatabase(t), logger, telemetry.OutgoingCalls)
	router.GET("/v1/orders/:id", func(c *gin.Context) {
		ctx := c.Request.Context()
		logger.WithGroup("order").InfoContext(ctx, "order read", "rows", 1)
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, called.URL, nil)
		if response, err := http.DefaultClient.Do(request); err == nil {
			response.Body.Close()
		}
		database.Test(ctx)
		_, inside := telemetry.OutgoingCalls.Tracer("tezt").Start(ctx, "tezt-inside")
		inside.End()
		c.Status(http.StatusOK)
	})

	call(router, http.MethodGet, "/v1/orders/tezt-id-42")
	stopTelemetry(t, telemetry)

	const expected = "GET /v1/orders/{id}"
	kinds := map[tracev1.Span_SpanKind]int{}
	for _, span := range collector.spans() {
		kinds[span.span.Kind]++
		wanted := expected
		if span.span.Kind == tracev1.Span_SPAN_KIND_INTERNAL {
			wanted = ""
		}
		if name := stringAttribute(span.span.Attributes, requestOperation); name != wanted {
			t.Errorf("the %s span %q carries the request name %q, expected %q", span.span.Kind, span.span.Name, name, wanted)
		}
	}
	if kinds[tracev1.Span_SPAN_KIND_SERVER] != 1 || kinds[tracev1.Span_SPAN_KIND_CLIENT] != 2 || kinds[tracev1.Span_SPAN_KIND_INTERNAL] != 1 {
		t.Errorf("expected the request's span, its two outgoing calls and one span inside it, got %v", kinds)
	}

	lines := collector.lines()
	onlyLine(t, lines, "order read")
	onlyLine(t, lines, "HTTP request")
	onlyLine(t, lines, "Database check: the database was not reached (ECONNREFUSED)")
	for _, line := range lines {
		if line.text() == "Health test passed: nothing to test" {
			continue
		}
		if name := stringAttribute(line.Attributes, requestOperation); name != expected {
			t.Errorf("the line %q carries the request name %q, expected %q", line.text(), name, expected)
		}
	}
}

// A request is named by its method and its route, with each changing part in braces, the
// one form of all five API templates. A call that matches no route is named by its method
// alone.
func TestRequestName_IsTheMethodAndTheRouteWithItsChangingPartsInBraces(t *testing.T) {
	routes := []string{"/v1/orders/:id", "/v1/orders/:id/lines/:line", "/v1/files/*path", `/v1/orders\:batch`}
	cases := []struct {
		name     string
		method   string
		address  string
		expected string
	}{
		{name: "no changing part", method: http.MethodGet, address: "/v1/hello", expected: "GET /v1/hello"},
		{name: "an id", method: http.MethodPost, address: "/v1/orders/42", expected: "POST /v1/orders/{id}"},
		{name: "two changing parts", method: http.MethodGet, address: "/v1/orders/42/lines/7", expected: "GET /v1/orders/{id}/lines/{line}"},
		{name: "the rest of the address", method: http.MethodGet, address: "/v1/files/2026/12/a.pdf", expected: "GET /v1/files/{path}"},
		{name: "a colon of the address itself", method: http.MethodPost, address: "/v1/orders:batch", expected: "POST /v1/orders:batch"},
		{name: "the database check", method: http.MethodGet, address: "/health/database", expected: "GET /health/database"},
		{name: "no route", method: http.MethodDelete, address: "/no-such-address/42", expected: "DELETE"},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			collector := newStandInNodeCollector(t)
			nameCollector(t, collector)
			router, telemetry, _ := newAppWithTelemetry(t, "info")
			for _, route := range routes {
				router.Any(route, func(c *gin.Context) { c.Status(http.StatusOK) })
			}

			call(router, testCase.method, testCase.address)
			stopTelemetry(t, telemetry)

			span := spanOfKind(t, collector.spans(), tracev1.Span_SPAN_KIND_SERVER)
			if name := stringAttribute(span.span.Attributes, requestOperation); name != testCase.expected {
				t.Errorf("the request's span is named %q, expected %q", name, testCase.expected)
			}
			line := onlyLine(t, collector.lines(), "HTTP request")
			if name := stringAttribute(line.Attributes, requestOperation); name != testCase.expected {
				t.Errorf("the request's line is named %q, expected %q", name, testCase.expected)
			}
		})
	}
}

// A health call makes no span of its own, but a line written while one is answered, and a
// call made out then, carry its name. The Logs page tells health records from the app's
// own by it.
func TestLineAndOutgoingCallOfAHealthCall_CarryItsName(t *testing.T) {
	collector := newStandInNodeCollector(t)
	nameCollector(t, collector)
	router, telemetry, logger := newAppWithTelemetry(t, "info")
	called := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(called.Close)

	// The app's own middleware, in its own order, before a health answer that writes a
	// line and calls out, as a customer's could.
	withHealthAnswer := gin.New()
	withHealthAnswer.Use(router.Handlers...)
	withHealthAnswer.GET("/health/live", func(c *gin.Context) {
		logger.WarnContext(c.Request.Context(), "still warming up")
		request, _ := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, called.URL, nil)
		if response, err := http.DefaultClient.Do(request); err == nil {
			response.Body.Close()
		}
	})
	call(withHealthAnswer, http.MethodGet, "/health/live")
	stopTelemetry(t, telemetry)

	const expected = "GET /health/live"
	line := onlyLine(t, collector.lines(), "still warming up")
	if name := stringAttribute(line.Attributes, requestOperation); name != expected {
		t.Errorf("the line carries the request name %q, expected %q", name, expected)
	}
	spans := collector.spans()
	if len(spans) != 1 {
		t.Fatalf("expected the outgoing call's span alone, got %d spans", len(spans))
	}
	if name := stringAttribute(spans[0].span.Attributes, requestOperation); spans[0].span.Kind != tracev1.Span_SPAN_KIND_CLIENT || name != expected {
		t.Errorf("the %s span carries the request name %q, expected %q on the outgoing call", spans[0].span.Kind, name, expected)
	}
}

func TestLineWrittenOutsideARequest_ArrivesWithoutARequestName(t *testing.T) {
	collector := newStandInNodeCollector(t)
	nameCollector(t, collector)
	_, telemetry, logger := newAppWithTelemetry(t, "info")

	logger.Info("Starting HTTP server")
	stopTelemetry(t, telemetry)

	line := onlyLine(t, collector.lines(), "Starting HTTP server")
	if hasAttributeNamed(line.Attributes, requestOperation) {
		t.Errorf("a line written outside a request carries a request name: %v", line.Attributes)
	}
}

// The app's log level is the lowest level of a line sent. The OpenTelemetry library takes
// every level by itself.
func TestLineBelowTheAppsLogLevel_IsNotSent_WhenTheShardNamesACollector(t *testing.T) {
	collector := newStandInNodeCollector(t)
	nameCollector(t, collector)
	_, telemetry, logger := newAppWithTelemetry(t, "warn")

	logger.Debug("below, debug")
	logger.With("component", "billing").Info("below, info")
	logger.WithGroup("billing").Info("below, info in a group")
	logger.Warn("at the level")
	logger.Error("above the level")
	stopTelemetry(t, telemetry)

	lines := collector.lines()
	onlyLine(t, lines, "at the level")
	onlyLine(t, lines, "above the level")
	if len(lines) != 2 {
		t.Errorf("expected the two lines at the app's level or above, %d arrived: %v", len(lines), lines)
	}
}

// The same holds for a line on its way to Application Insights.
func TestLineBelowTheAppsLogLevel_IsNotSent_WhenTheShardNamesNoNodeCollector(t *testing.T) {
	collector := newStandInBesideTheApp(t)
	_, telemetry, logger := newAppWithTelemetry(t, "info")

	logger.Debug("below, debug")
	logger.Info("at the level")
	stopTelemetry(t, telemetry)

	lines := collector.lines()
	onlyLine(t, lines, "at the level")
	for _, line := range lines {
		if line.text() == "below, debug" {
			t.Error("a debug line of an app at the level info was sent")
		}
	}
}

// A panic in a request arrives as one line with its type, message and stack, in
// OpenTelemetry's own names. A Go error holds no stack, so a line that logs one carries
// its type and message.
func TestPanicAndLoggedError_ArriveWithTheirTypeMessageAndStack(t *testing.T) {
	captureGinOutput(t)
	collector := newStandInNodeCollector(t)
	nameCollector(t, collector)
	router, telemetry, logger := newAppWithTelemetry(t, "info")
	router.GET("/boom", func(c *gin.Context) {
		logger.ErrorContext(c.Request.Context(), "order not saved", "error", errors.New("no such order"))
		panic(errors.New("boom"))
	})

	call(router, http.MethodGet, "/boom")
	stopTelemetry(t, telemetry)

	lines := collector.lines()
	panicLine := onlyLine(t, lines, "Unhandled panic in request")
	loggedError := onlyLine(t, lines, "order not saved")
	for line, message := range map[*receivedLine]string{&panicLine: "boom", &loggedError: "no such order"} {
		if kind := stringAttribute(line.Attributes, "exception.type"); kind != "*errors.errorString" {
			t.Errorf("the line %q carries the exception type %q", line.text(), kind)
		}
		if carried := stringAttribute(line.Attributes, "exception.message"); carried != message {
			t.Errorf("the line %q carries the exception message %q, expected %q", line.text(), carried, message)
		}
	}
	if stack := stringAttribute(panicLine.Attributes, "exception.stacktrace"); !strings.Contains(stack, "log_lines_test.go") {
		t.Errorf("the stack does not name the file that panicked:\n%s", stack)
	}
}

// The collector refuses a call over 4 MB whole. 512 errors at once, each with a long
// stack, all arrive, because they go in small calls and each stack is cut.
func TestBurstOfErrorsWithLongStacks_AllArrive_WhenTheCollectorRefusesACallOver4MB(t *testing.T) {
	collector := newStandInNodeCollector(t)
	nameCollector(t, collector)
	_, telemetry, logger := newAppWithTelemetry(t, "error")
	stack := strings.Repeat("s", 40_000)

	for index := range 512 {
		logger.Error("failed", "index", index, "exception.stacktrace", stack)
	}
	stopTelemetry(t, telemetry)

	expectEveryIndexOnce(t, func(yield func([]*commonv1.KeyValue)) {
		for _, line := range collector.lines() {
			yield(line.Attributes)
		}
	})
	for _, batch := range collector.lineBatches {
		if held := len(linesOf(batch)); held > 50 {
			t.Errorf("one call held %d lines, expected 50 at most", held)
		}
	}
}

// The same holds for the spans, which go to the same collector and can carry an error
// with its stack.
func TestBurstOfSpansWithLongStacks_AllArrive_WhenTheCollectorRefusesACallOver4MB(t *testing.T) {
	collector := newStandInNodeCollector(t)
	nameCollector(t, collector)
	_, telemetry, _ := newAppWithTelemetry(t, "error")
	stack := otelattribute.String("exception.stacktrace", strings.Repeat("s", 40_000))

	tracer := telemetry.OutgoingCalls.Tracer("tezt")
	for index := range 512 {
		_, span := tracer.Start(context.Background(), "tezt", trace.WithAttributes(otelattribute.Int("index", index)))
		span.AddEvent("exception", trace.WithAttributes(stack))
		span.End()
	}
	stopTelemetry(t, telemetry)

	expectEveryIndexOnce(t, func(yield func([]*commonv1.KeyValue)) {
		for _, span := range collector.spans() {
			yield(slices.Concat(span.span.Attributes, span.span.Events[0].Attributes))
		}
	})
	for _, batch := range collector.batches {
		held := 0
		for _, resourceSpans := range batch.ResourceSpans {
			for _, scopeSpans := range resourceSpans.ScopeSpans {
				held += len(scopeSpans.Spans)
			}
		}
		if held > 50 {
			t.Errorf("one call held %d spans, expected 50 at most", held)
		}
	}
}

// A line's own text and its stack are cut at 32,768 bytes, and any other value at 4,096,
// the name of a caller's made-up method among them.
func TestLongLine_ArrivesCutToItsLimits(t *testing.T) {
	collector := newStandInNodeCollector(t)
	nameCollector(t, collector)
	router, telemetry, logger := newAppWithTelemetry(t, "info")
	long := strings.Repeat("é", 40_000)
	router.NoRoute(func(c *gin.Context) {
		logger.ErrorContext(c.Request.Context(), long, "exception.stacktrace", long, "note", long)
	})

	call(router, strings.Repeat("M", 5_000), "/v1/hello")
	stopTelemetry(t, telemetry)

	lines := collector.lines()
	index := slices.IndexFunc(lines, func(line receivedLine) bool { return strings.HasPrefix(line.text(), "é") })
	if index < 0 {
		t.Fatalf("the long line did not arrive among %d lines", len(lines))
	}
	line := lines[index]
	for name, held := range map[string]struct {
		text  string
		limit int
	}{
		"text":  {text: line.text(), limit: 32_768},
		"stack": {text: stringAttribute(line.Attributes, "exception.stacktrace"), limit: 32_768},
		"note":  {text: stringAttribute(line.Attributes, "note"), limit: 4_096},
		"name":  {text: stringAttribute(line.Attributes, requestOperation), limit: 4_096},
	} {
		// A two-byte character that does not fit whole leaves one byte unused.
		if length := len(held.text); length > held.limit || length < held.limit-1 || !strings.HasSuffix(held.text, "[cut]") {
			t.Errorf("the %s arrived with %d bytes, expected %d ending in the mark", name, length, held.limit)
		}
	}
}

// expectEveryIndexOnce fails unless the records, given by their attributes, are the 512
// that were sent, each once, with its stack cut to 32,768 bytes, the mark included.
func expectEveryIndexOnce(t *testing.T, eachRecord func(yield func([]*commonv1.KeyValue))) {
	t.Helper()
	arrived := map[int64]int{}
	eachRecord(func(attributes []*commonv1.KeyValue) {
		for _, pair := range attributes {
			if pair.Key == "index" {
				arrived[pair.Value.GetIntValue()]++
			}
		}
		if stack := stringAttribute(attributes, "exception.stacktrace"); len(stack) != 32_768 || !strings.HasSuffix(stack, "s[cut]") {
			t.Errorf("a stack arrived with %d bytes, ending in %q, expected 32768 ending in the mark", len(stack), stack[max(0, len(stack)-10):])
		}
	})
	for index := range int64(512) {
		if arrived[index] != 1 {
			t.Errorf("the record %d arrived %d times, expected once", index, arrived[index])
		}
	}
}

// reportedSendFailures gets a value each time the app has finished handling a failed send
// that OpenTelemetry reported to it.
func reportedSendFailures(t *testing.T) <-chan struct{} {
	t.Helper()
	reported := make(chan struct{}, 100)
	appsHandler := otel.GetErrorHandler()
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		appsHandler.Handle(err)
		reported <- struct{}{}
	}))
	t.Cleanup(func() { otel.SetErrorHandler(appsHandler) })
	return reported
}

// The library's own messages about a failed send never become lines of the app: each
// would fail in its turn and make the next one.
func TestFailedSend_MakesNoNewLine_WhenTheCollectorRefusesTheLines(t *testing.T) {
	collector := newStandInNodeCollector(t)
	collector.refusesLines = true
	nameCollector(t, collector)
	_, telemetry, logger := newAppWithTelemetry(t, "debug")
	previousDefault := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(previousDefault) })
	reported := reportedSendFailures(t)

	for range 120 {
		logger.Info("a line of the app")
	}
	// The app stops only once a failure has been reported, so a line made from it would
	// still leave with the last send.
	select {
	case <-reported:
	case <-time.After(10 * time.Second):
		t.Fatal("the refused send was not reported within 10 seconds")
	}
	if err := telemetry.Shutdown(context.Background()); err == nil {
		t.Fatal("expected the refused send to be reported when the telemetry stops")
	}

	for _, line := range collector.lines() {
		if text := line.text(); text != "a line of the app" && text != "Health test passed: nothing to test" {
			t.Errorf("a failed send made the line %q", text)
		}
	}
	if sent := len(collector.lines()); sent != 121 {
		t.Errorf("the collector was sent %d lines, expected the app's 121 once each", sent)
	}
}

// The request's name goes to the collector alone: the console and the log files keep
// every line as it was.
func TestConsoleAndLogFiles_DoNotCarryTheRequestName_WhenTheShardNamesACollector(t *testing.T) {
	collector := newStandInNodeCollector(t)
	nameCollector(t, collector)
	_, telemetry, _ := newAppWithTelemetry(t, "error")

	console, consoleWriter, err := os.Pipe()
	if err != nil {
		t.Fatalf("cannot stand in for the console: %v", err)
	}
	previousStdout := os.Stdout
	os.Stdout = consoleWriter
	folder := t.TempDir()
	logger, closeLogger := observability.NewLogger(observability.LogConfig{Level: "info", ServiceName: serviceName, OTelEnabled: telemetry.LogsExported, FileEnabled: true, FileDirectory: folder})
	os.Stdout = previousStdout

	ctx := observability.WithRequestOperation(context.Background(), "GET /v1/orders/{id}")
	logger.InfoContext(ctx, "order read")
	closeLogger()
	consoleWriter.Close()
	stopTelemetry(t, telemetry)

	onlyLine(t, collector.lines(), "order read")
	written := map[string]string{}
	onConsole, _ := io.ReadAll(console)
	written["the console"] = string(onConsole)
	files, _ := filepath.Glob(filepath.Join(folder, "log-*"))
	for _, file := range files {
		content, _ := os.ReadFile(file)
		written[filepath.Ext(file)+" file"] = string(content)
	}
	if len(written) != 3 {
		t.Fatalf("expected the console and two files, got %d: %v", len(written), files)
	}
	for place, text := range written {
		if !strings.Contains(text, "order read") || strings.Contains(text, requestOperation) {
			t.Errorf("%s does not hold the line as it was: %s", place, text)
		}
	}
}

// standInBesideTheApp stands in for the collector beside the app, which takes OTLP over
// HTTP and sends it on to Application Insights.
type standInBesideTheApp struct {
	mu          sync.Mutex
	batches     []*collectortrace.ExportTraceServiceRequest
	lineBatches []*collectorlogs.ExportLogsServiceRequest
}

// newStandInBesideTheApp starts one and points the app at it, as a shard that names no
// node collector does (every Azure shard).
func newStandInBesideTheApp(t *testing.T) *standInBesideTheApp {
	t.Helper()
	collector := &standInBesideTheApp{}
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		collector.mu.Lock()
		defer collector.mu.Unlock()
		switch r.URL.Path {
		case "/v1/logs":
			batch := &collectorlogs.ExportLogsServiceRequest{}
			if err := proto.Unmarshal(body, batch); err != nil {
				t.Errorf("the lines could not be read: %v", err)
			}
			collector.lineBatches = append(collector.lineBatches, batch)
		case "/v1/traces":
			batch := &collectortrace.ExportTraceServiceRequest{}
			if err := proto.Unmarshal(body, batch); err != nil {
				t.Errorf("the traces could not be read: %v", err)
			}
			collector.batches = append(collector.batches, batch)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")
	// The image builder sets this in every step of a build, and it wins over the address above.
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	return collector
}

func (collector *standInBesideTheApp) lines() []receivedLine {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	return linesOf(collector.lineBatches...)
}

func (collector *standInBesideTheApp) spans() []receivedSpan {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	return (&standInNodeCollector{batches: collector.batches}).spans()
}

// On a shard that names no node collector nothing is added and nothing is cut: a request's
// span and line carry the names they always did, in their order, and a long stack arrives
// whole.
func TestRecordsStayAsTheyWere_WhenTheShardNamesNoNodeCollector(t *testing.T) {
	collector := newStandInBesideTheApp(t)
	router, telemetry, logger := newAppWithTelemetry(t, "info")
	stack := strings.Repeat("s", 40_000)
	router.GET("/v1/orders/:id", func(c *gin.Context) {
		logger.ErrorContext(c.Request.Context(), "failed", "exception.stacktrace", stack, "tags", []string{"a", "b"})
	})

	call(router, http.MethodGet, "/v1/orders/42")
	stopTelemetry(t, telemetry)

	namesOf := func(attributes []*commonv1.KeyValue) string {
		names := make([]string, len(attributes))
		for index, pair := range attributes {
			names[index] = pair.Key
		}
		return strings.Join(names, " ")
	}
	span := spanOfKind(t, collector.spans(), tracev1.Span_SPAN_KIND_SERVER).span
	if span.Name != "GET /v1/orders/:id" {
		t.Errorf("the request's span is named %q, expected the name Azure shows today", span.Name)
	}
	if names := namesOf(span.Attributes); names != "server.address http.request.method url.scheme network.peer.address network.peer.port client.address url.path network.protocol.version http.route http.response.status_code" {
		t.Errorf("the request's span carries other names than before: %s", names)
	}
	requestLine := onlyLine(t, collector.lines(), "HTTP request")
	if names := namesOf(requestLine.Attributes); names != "service.name service.version deployment.environment StatusCode RequestMethod RequestPath Elapsed CorrelationId Environment UserAgent ClientIPAddress ClientPort Port MachineName" {
		t.Errorf("the request line carries other names than before: %s", names)
	}
	failed := onlyLine(t, collector.lines(), "failed")
	if arrived := stringAttribute(failed.Attributes, "exception.stacktrace"); arrived != stack {
		t.Errorf("the stack arrived with %d bytes, expected all %d", len(arrived), len(stack))
	}
	if names := namesOf(failed.Attributes); names != "service.name service.version deployment.environment exception.stacktrace tags CorrelationId" {
		t.Errorf("the line carries other names than before: %s", names)
	}
}

// Bytes that are no text are replaced wherever a line or a span holds them, so a record
// can always be sent.
func TestBytesThatAreNoText_AreReplacedInEveryRecord_WhenTheShardNamesACollector(t *testing.T) {
	collector := newStandInNodeCollector(t)
	nameCollector(t, collector)
	router, telemetry, logger := newAppWithTelemetry(t, "info")
	router.GET("/v1/orders/:id", func(c *gin.Context) {
		logger.InfoContext(c.Request.Context(), "read "+c.Param("id"), slog.Group("order", "id", c.Param("id")), "ids", []string{c.Param("id")})
		trace.SpanFromContext(c.Request.Context()).RecordError(errors.New("no order " + c.Param("id")))
	})

	call(router, http.MethodGet, "/v1/hello")
	call(router, http.MethodGet, "/v1/orders/"+url.PathEscape("a\xffb"))
	stopTelemetry(t, telemetry)

	arrived := map[string]int{}
	for _, line := range collector.lines() {
		if line.text() == "HTTP request" {
			arrived["line "+stringAttribute(line.Attributes, "RequestPath")]++
		}
	}
	for _, span := range collector.spans() {
		arrived["span "+stringAttribute(span.span.Attributes, "url.path")]++
	}
	for _, expected := range []string{"line /v1/hello", "line /v1/orders/a\ufffdb", "span /v1/hello", "span /v1/orders/a\ufffdb"} {
		if arrived[expected] != 1 {
			t.Errorf("the %q arrived %d times, expected once among %v", expected, arrived[expected], arrived)
		}
	}

	read := onlyLine(t, collector.lines(), "read a\ufffdb")
	if order := stringAttribute(read.Attributes, "order"); order != `{"id":"a\ufffdb"}` {
		t.Errorf("the group with the broken character arrived as %q", order)
	}
	if ids := stringAttribute(read.Attributes, "ids"); ids != `["a\ufffdb"]` {
		t.Errorf("the list with the broken character arrived as %q", ids)
	}
}

// The same holds on the way to Application Insights.
func TestBytesThatAreNoText_AreReplacedInEveryRecord_WhenTheShardNamesNoNodeCollector(t *testing.T) {
	collector := newStandInBesideTheApp(t)
	router, telemetry, _ := newAppWithTelemetry(t, "info")

	call(router, http.MethodGet, "/v1/hello")
	call(router, http.MethodGet, "/v1/"+url.PathEscape("a\xffb"))
	stopTelemetry(t, telemetry)

	arrived := map[string]int{}
	for _, line := range collector.lines() {
		if line.text() == "HTTP request" {
			arrived["line "+stringAttribute(line.Attributes, "RequestPath")]++
		}
	}
	for _, span := range collector.spans() {
		arrived["span "+stringAttribute(span.span.Attributes, "url.path")]++
	}
	for _, expected := range []string{"line /v1/hello", "line /v1/a\ufffdb", "span /v1/hello", "span /v1/a\ufffdb"} {
		if arrived[expected] != 1 {
			t.Errorf("the %q arrived %d times, expected once among %v", expected, arrived[expected], arrived)
		}
	}
}

// The trace a request hands on is the one its lines carry, so the lines of two apps that
// call each other read as one.
func TestLineOfARequest_CarriesTheCallersTrace_WhenTheCallerSendsOne(t *testing.T) {
	collector := newStandInNodeCollector(t)
	nameCollector(t, collector)
	router, telemetry, _ := newAppWithTelemetry(t, "info")

	const callersTrace = "0af7651916cd43dd8448eb211c80319c"
	request := httptest.NewRequest(http.MethodGet, "/v1/hello", nil)
	request.Header.Set("traceparent", "00-"+callersTrace+"-b7ad6b7169203331-01")
	router.ServeHTTP(httptest.NewRecorder(), request)
	stopTelemetry(t, telemetry)

	line := onlyLine(t, collector.lines(), "Hello endpoint accessed")
	if carried := hex.EncodeToString(line.TraceId); carried != callersTrace {
		t.Errorf("the line carries the trace %s, expected the caller's %s", carried, callersTrace)
	}
}
