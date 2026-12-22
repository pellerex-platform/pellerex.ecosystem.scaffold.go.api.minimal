package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"RepoUniqueNormalisedIdentifier/config"
	"RepoUniqueNormalisedIdentifier/databasecheck"
	"RepoUniqueNormalisedIdentifier/health"
	"RepoUniqueNormalisedIdentifier/observability"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	otelattribute "go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// recordedLogs keeps every record the OpenTelemetry logs pipeline exports, so a
// test can read what would have been sent to Azure Monitor.
type recordedLogs struct {
	mu      sync.Mutex
	records []sdklog.Record
}

func (r *recordedLogs) Export(_ context.Context, records []sdklog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, record := range records {
		r.records = append(r.records, record.Clone())
	}
	return nil
}

func (r *recordedLogs) Shutdown(context.Context) error   { return nil }
func (r *recordedLogs) ForceFlush(context.Context) error { return nil }

// find returns the first exported record with the given message.
func (r *recordedLogs) find(t *testing.T, message string) sdklog.Record {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, record := range r.records {
		if record.Body().AsString() == message {
			return record
		}
	}
	t.Fatalf("no record with the message %q was exported", message)
	return sdklog.Record{}
}

// count returns how many records have been exported so far.
func (r *recordedLogs) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.records)
}

// attribute returns the value of one attribute of an exported record.
func attribute(t *testing.T, record sdklog.Record, key string) otelattribute.Value {
	t.Helper()
	var value otelattribute.Value
	found := false
	record.WalkAttributes(func(pair otelattribute.KeyValue) bool {
		if string(pair.Key) == key {
			value = pair.Value
			found = true
		}
		return !found
	})
	if !found {
		t.Fatalf("the record %q has no attribute %q", record.Body().AsString(), key)
	}
	return value
}

// captureGinOutput keeps what gin itself prints to stderr and drops its route
// listing, so a test can tell whether gin printed a panic in readable form.
func captureGinOutput(t *testing.T) *bytes.Buffer {
	t.Helper()
	printed := &bytes.Buffer{}
	previousErrorWriter, previousWriter := gin.DefaultErrorWriter, gin.DefaultWriter
	gin.DefaultErrorWriter, gin.DefaultWriter = printed, io.Discard
	t.Cleanup(func() { gin.DefaultErrorWriter, gin.DefaultWriter = previousErrorWriter, previousWriter })
	return printed
}

// newTestRouter builds the service's real router and logger, in the given gin
// mode, on top of an in-memory trace exporter and an in-memory logs exporter.
func newTestRouter(t *testing.T, mode string) (*gin.Engine, *tracetest.InMemoryExporter, *recordedLogs) {
	t.Helper()
	gin.SetMode(mode)
	t.Cleanup(func() { gin.SetMode(gin.TestMode) })

	spans := tracetest.NewInMemoryExporter()
	previousTracerProvider := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(previousTracerProvider) })

	logs := &recordedLogs{}
	previousLoggerProvider := otel.GetLoggerProvider()
	otel.SetLoggerProvider(sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(logs))))
	t.Cleanup(func() { otel.SetLoggerProvider(previousLoggerProvider) })

	logger, closeLogger := observability.NewLogger(observability.LogConfig{
		Level:          "debug",
		ServiceName:    serviceName,
		ServiceVersion: serviceVersion,
		Environment:    "development",
		OTelEnabled:    true,
	})
	t.Cleanup(closeLogger)

	// The health test runs once, so the health addresses have a result to answer from
	healthTester := health.NewTester(logger)
	healthTester.Test(context.Background())

	cfg := &config.Config{Environment: "development", Port: "8080", LogLevel: "debug"}
	return newRouter(cfg, logger, healthTester, databasecheck.New("", logger, tracenoop.NewTracerProvider())), spans, logs
}

// requestSpan returns the one span a single request produces.
func requestSpan(t *testing.T, spans *tracetest.InMemoryExporter) tracetest.SpanStub {
	t.Helper()
	recorded := spans.GetSpans()
	if len(recorded) != 1 {
		t.Fatalf("expected one span for the request, got %d", len(recorded))
	}
	if !recorded[0].SpanContext.TraceID().IsValid() {
		t.Fatal("the request's span has no trace id")
	}
	return recorded[0]
}

func TestRequestThatPanicsIsLoggedUnderItsRequest(t *testing.T) {
	printedByGin := captureGinOutput(t)
	router, spans, logs := newTestRouter(t, gin.ReleaseMode)
	router.GET("/boom", func(*gin.Context) { panic("boom") })

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/boom", nil))

	if response.Code != http.StatusInternalServerError {
		t.Fatalf("expected a 500 response, got %d", response.Code)
	}

	span := requestSpan(t, spans)
	traceID := span.SpanContext.TraceID()

	panicRecord := logs.find(t, "Unhandled panic in request")
	if panicRecord.Severity() != otellog.SeverityError {
		t.Errorf("expected the panic at error severity, got %v", panicRecord.Severity())
	}
	if panicRecord.TraceID() != traceID {
		t.Errorf("the panic record carries trace id %s, the request has %s", panicRecord.TraceID(), traceID)
	}
	if message := attribute(t, panicRecord, "exception.message").AsString(); message != "boom" {
		t.Errorf("expected exception.message %q, got %q", "boom", message)
	}
	if kind := attribute(t, panicRecord, "exception.type").AsString(); kind != "string" {
		t.Errorf("expected exception.type %q, got %q", "string", kind)
	}
	if stack := attribute(t, panicRecord, "exception.stacktrace").AsString(); !strings.Contains(stack, "main_test.go") {
		t.Errorf("the stack trace does not name the file that panicked:\n%s", stack)
	}
	if path := attribute(t, panicRecord, "RequestPath").AsString(); path != "/boom" {
		t.Errorf("expected RequestPath %q, got %q", "/boom", path)
	}

	// The request line is still written for a request that crashed, with its real status
	requestRecord := logs.find(t, "HTTP request")
	if status := attribute(t, requestRecord, "StatusCode").AsInt64(); status != http.StatusInternalServerError {
		t.Errorf("expected the request line to say 500, got %d", status)
	}
	if requestRecord.TraceID() != traceID {
		t.Errorf("the request line carries trace id %s, the request has %s", requestRecord.TraceID(), traceID)
	}

	if span.Status.Code != codes.Error {
		t.Errorf("expected the request's span to be marked as an error, got %v", span.Status.Code)
	}
	recordedOnSpan := false
	for _, event := range span.Events {
		if event.Name == "exception" {
			recordedOnSpan = true
		}
	}
	if !recordedOnSpan {
		t.Error("the panic was not recorded on the request's span")
	}

	// Deployed (release mode), the structured record is the only copy of the panic
	if printedByGin.Len() != 0 {
		t.Errorf("gin printed the panic by itself in release mode:\n%s", printedByGin.String())
	}
}

func TestPanicIsAlsoPrintedReadablyInDebugMode(t *testing.T) {
	printedByGin := captureGinOutput(t)
	router, _, logs := newTestRouter(t, gin.DebugMode)
	router.GET("/boom", func(*gin.Context) { panic("boom") })

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/boom", nil))

	if response.Code != http.StatusInternalServerError {
		t.Fatalf("expected a 500 response, got %d", response.Code)
	}
	if !strings.Contains(printedByGin.String(), "panic recovered") {
		t.Errorf("gin did not print the panic in readable form in debug mode:\n%s", printedByGin.String())
	}
	logs.find(t, "Unhandled panic in request")
}

func TestHandlerLogLinesCarryTheirRequest(t *testing.T) {
	cases := []struct {
		path    string
		message string
	}{
		{path: "/v1/hello", message: "Hello endpoint accessed"},
	}

	for _, testCase := range cases {
		t.Run(testCase.path, func(t *testing.T) {
			router, spans, logs := newTestRouter(t, gin.ReleaseMode)

			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, testCase.path, nil))

			traceID := requestSpan(t, spans).SpanContext.TraceID()

			handlerRecord := logs.find(t, testCase.message)
			if handlerRecord.TraceID() != traceID {
				t.Errorf("the handler's record carries trace id %s, the request has %s", handlerRecord.TraceID(), traceID)
			}

			requestRecord := logs.find(t, "HTTP request")
			if requestRecord.TraceID() != traceID {
				t.Errorf("the request line carries trace id %s, the request has %s", requestRecord.TraceID(), traceID)
			}
			if status := attribute(t, requestRecord, "StatusCode").AsInt64(); status != int64(response.Code) {
				t.Errorf("the request line says %d, the response was %d", status, response.Code)
			}
		})
	}
}

// The header and the attribute the correlation id travels under are written out
// here on purpose: the platform's proxy sends the one and the portal's Logs tab
// reads the other by these exact names, so a rename must fail a test.
const (
	correlationIDHeader    = "X-Correlation-Id"
	correlationIDAttribute = "CorrelationId"
)

// correlationIDs returns every value an exported record holds under the
// correlation id's attribute name.
func correlationIDs(record sdklog.Record) []string {
	var values []string
	record.WalkAttributes(func(pair otelattribute.KeyValue) bool {
		if pair.Key == correlationIDAttribute {
			values = append(values, pair.Value.AsString())
		}
		return true
	})
	return values
}

// expectCorrelationID fails unless the record with the given message carries
// the id.
func expectCorrelationID(t *testing.T, logs *recordedLogs, message string, expected string) {
	t.Helper()
	ids := correlationIDs(logs.find(t, message))
	if len(ids) != 1 || ids[0] != expected {
		t.Errorf("expected the record %q to carry the correlation id %q, got %q", message, expected, ids)
	}
}

// callHello calls the sample endpoint, with the given correlation id when it is
// not empty, and returns the id on the reply.
func callHello(router *gin.Engine, sent string) string {
	request := httptest.NewRequest(http.MethodGet, "/v1/hello", nil)
	if sent != "" {
		request.Header.Set(correlationIDHeader, sent)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response.Header().Get(correlationIDHeader)
}

func TestCallersCorrelationIDIsReturnedAndOnEveryLineOfTheRequest(t *testing.T) {
	// One of every kind of character an id may hold, with both ends of each range
	const sent = "azAZ09-_.Order-42"
	router, _, logs := newTestRouter(t, gin.ReleaseMode)

	if returned := callHello(router, sent); returned != sent {
		t.Errorf("expected the reply to carry the caller's id %q, got %q", sent, returned)
	}

	expectCorrelationID(t, logs, "HTTP request", sent)
	expectCorrelationID(t, logs, "Hello endpoint accessed", sent)
}

func TestCallWithoutCorrelationIDIsGivenANewOne(t *testing.T) {
	router, _, logs := newTestRouter(t, gin.ReleaseMode)

	returned := callHello(router, "")
	if _, err := uuid.Parse(returned); err != nil {
		t.Fatalf("expected the reply to carry a new id, got %q", returned)
	}

	expectCorrelationID(t, logs, "HTTP request", returned)
	expectCorrelationID(t, logs, "Hello endpoint accessed", returned)
}

func TestLongestCorrelationIDTakenAsSentHas128Characters(t *testing.T) {
	sent := strings.Repeat("a", 128)
	router, _, logs := newTestRouter(t, gin.ReleaseMode)

	if returned := callHello(router, sent); returned != sent {
		t.Errorf("expected an id of 128 characters to be taken as sent, got %q", returned)
	}

	expectCorrelationID(t, logs, "HTTP request", sent)
}

func TestCorrelationIDThatIsNotSafeToLogIsReplaced(t *testing.T) {
	cases := []struct {
		name string
		sent string
	}{
		{name: "longer than 128 characters", sent: strings.Repeat("a", 129)},
		{name: "a space", sent: "abc def"},
		{name: "two ids in one header", sent: "abc,abc"},
		{name: "a line break", sent: "abc\ndef"},
		{name: "a character outside ASCII", sent: "abc\u00efdef"},
		{name: "markup", sent: "<script>"},
		{name: "the character before the digits", sent: "abc/def"},
		{name: "the character after the digits", sent: "abc:def"},
		{name: "the character before the capital letters", sent: "abc@def"},
		{name: "the character after the capital letters", sent: "abc[def"},
		{name: "the character before the small letters", sent: "abc`def"},
		{name: "the character after the small letters", sent: "abc{def"},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			router, _, logs := newTestRouter(t, gin.ReleaseMode)

			returned := callHello(router, testCase.sent)
			if _, err := uuid.Parse(returned); err != nil {
				t.Fatalf("expected the reply to carry a new id, got %q", returned)
			}

			expectCorrelationID(t, logs, "HTTP request", returned)
			expectCorrelationID(t, logs, "Hello endpoint accessed", returned)
		})
	}
}

func TestPanicRecordCarriesTheRequestsCorrelationID(t *testing.T) {
	const sent = "panic-7"
	captureGinOutput(t)
	router, _, logs := newTestRouter(t, gin.ReleaseMode)
	router.GET("/boom", func(*gin.Context) { panic("boom") })

	request := httptest.NewRequest(http.MethodGet, "/boom", nil)
	request.Header.Set(correlationIDHeader, sent)
	router.ServeHTTP(httptest.NewRecorder(), request)

	expectCorrelationID(t, logs, "Unhandled panic in request", sent)
	expectCorrelationID(t, logs, "HTTP request", sent)
}

// Kubernetes calls the health addresses once a minute and the health test writes
// its own line, so a call to them writes nothing: no request line, no span (which
// Application Insights would keep as a request record), no other record.
func TestHealthRequestsWriteNothingToTheLog(t *testing.T) {
	for _, path := range []string{"/health/startup", "/health/live", "/health/ready", "/health/ready?probe=1"} {
		t.Run(path, func(t *testing.T) {
			router, spans, logs := newTestRouter(t, gin.ReleaseMode)
			before := logs.count()

			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))

			if response.Code != http.StatusOK || response.Body.String() != "Healthy" {
				t.Fatalf("expected 200 Healthy, got %d %q", response.Code, response.Body.String())
			}
			if written := logs.count() - before; written != 0 {
				t.Errorf("a call to %s wrote %d records", path, written)
			}
			if recorded := len(spans.GetSpans()); recorded != 0 {
				t.Errorf("a call to %s recorded %d spans", path, recorded)
			}
		})
	}
}

// Only the three health addresses are left out: an address that merely starts
// like one keeps its request line and its span.
func TestAddressNextToAHealthAddressIsStillLogged(t *testing.T) {
	router, spans, logs := newTestRouter(t, gin.ReleaseMode)

	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health/readyz", nil))

	requestRecord := logs.find(t, "HTTP request")
	if path := attribute(t, requestRecord, "RequestPath").AsString(); path != "/health/readyz" {
		t.Errorf("expected the request line for /health/readyz, got %q", path)
	}
	requestSpan(t, spans)
}

// Only Pellerex's move job asks the database check, rarely, so its call keeps its
// request line and its span, unlike the three health addresses.
func TestDatabaseCheckCallKeepsItsRequestLineAndSpan(t *testing.T) {
	router, spans, logs := newTestRouter(t, gin.ReleaseMode)

	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health/database", nil))

	requestRecord := logs.find(t, "HTTP request")
	if path := attribute(t, requestRecord, "RequestPath").AsString(); path != "/health/database" {
		t.Errorf("expected the request line for /health/database, got %q", path)
	}
	requestSpan(t, spans)
}

// A database that is down answers only at the database address: startup, live and
// ready answer as before, so Kubernetes neither restarts the app's copies nor takes
// them out of traffic. The database answer names nothing of the database.
func TestHealthAddressesAnswerAsBeforeWhileTheDatabaseIsDown(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	t.Cleanup(func() { gin.SetMode(gin.TestMode) })

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("cannot find a free local port: %v", err)
	}
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	listener.Close()
	connectionString := "Server=tcp:" + host + "," + port + ";Initial Catalog=tezt-orders;User ID=tezt-user;Password=tezt-password;Encrypt=True;Connection Timeout=30;"

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	healthTester := health.NewTester(logger)
	healthTester.Test(context.Background())
	cfg := &config.Config{Environment: "development", Port: "8080"}
	router := newRouter(cfg, logger, healthTester, databasecheck.New(connectionString, logger, tracenoop.NewTracerProvider()))

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/health/database", nil))
	if response.Code != http.StatusServiceUnavailable || response.Body.String() != `{"database":"not-reached"}` {
		t.Fatalf(`expected 503 {"database":"not-reached"}, got %d %s`, response.Code, response.Body.String())
	}

	for _, path := range []string{"/health/startup", "/health/live", "/health/ready"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK || response.Body.String() != "Healthy" {
			t.Errorf("%s answered %d %q while the database is down, expected 200 Healthy", path, response.Code, response.Body.String())
		}
	}
}

// Every reply tells browsers and proxies to keep no copy: a health answer, the
// sample route, an address the API does not have and a request that crashed.
func TestReply_CarriesNoStore_WhenAnyRouteAnswers(t *testing.T) {
	cases := []struct {
		name   string
		path   string
		status int
	}{
		{name: "a health address", path: "/health/ready", status: http.StatusOK},
		{name: "the sample route", path: "/v1/hello", status: http.StatusOK},
		{name: "an address the API does not have", path: "/no-such-address", status: http.StatusNotFound},
		{name: "a request that crashed", path: "/boom", status: http.StatusInternalServerError},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			captureGinOutput(t)
			router, _, _ := newTestRouter(t, gin.ReleaseMode)
			router.GET("/boom", func(*gin.Context) { panic("boom") })

			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, testCase.path, nil))

			if response.Code != testCase.status {
				t.Fatalf("expected %s to answer %d, got %d", testCase.path, testCase.status, response.Code)
			}
			if cacheControl := response.Header().Get("Cache-Control"); cacheControl != "no-store" {
				t.Errorf("the reply to %s says Cache-Control %q, expected %q", testCase.path, cacheControl, "no-store")
			}
		})
	}
}

// Browsers may call the API only from a website in cors_allowed_origins. With no
// website listed the API starts without CORS handling (which cannot take an empty
// list) and sends no origin header; with one website listed only that website gets
// its header, and never with credentials.
func TestWebsiteHeader_GoesOnlyToAListedWebsite_WhenABrowserCalls(t *testing.T) {
	cases := []struct {
		name     string
		websites []string
		origin   string
		expected string
	}{
		{name: "no website listed", websites: []string{}, origin: "https://example.com", expected: ""},
		{name: "the listed website", websites: []string{"https://app.example.com"}, origin: "https://app.example.com", expected: "https://app.example.com"},
		{name: "a website not listed", websites: []string{"https://app.example.com"}, origin: "https://example.com", expected: ""},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			gin.SetMode(gin.ReleaseMode)
			t.Cleanup(func() { gin.SetMode(gin.TestMode) })

			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			cfg := &config.Config{
				Environment:        "development",
				Port:               "8080",
				CORSAllowedOrigins: testCase.websites,
				CORSAllowedMethods: []string{"GET", "POST"},
				CORSAllowedHeaders: []string{"Authorization", "Content-Type"},
			}
			router := newRouter(cfg, logger, health.NewTester(logger), databasecheck.New("", logger, tracenoop.NewTracerProvider()))

			request := httptest.NewRequest(http.MethodGet, "/v1/hello", nil)
			request.Header.Set("Origin", testCase.origin)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			if allowed := response.Header().Get("Access-Control-Allow-Origin"); allowed != testCase.expected {
				t.Errorf("a call from %s got Access-Control-Allow-Origin %q, expected %q", testCase.origin, allowed, testCase.expected)
			}
			if credentials := response.Header().Get("Access-Control-Allow-Credentials"); credentials != "" {
				t.Errorf("a call from %s got Access-Control-Allow-Credentials %q, expected none", testCase.origin, credentials)
			}
		})
	}
}

// A new app lists no website in quality assurance, staging and production, so no
// browser website may call it until the developer lists one. With no config file
// at all the list is empty too.
func TestWebsiteList_IsEmpty_WhenANewAppIsDeployed(t *testing.T) {
	for _, environment := range []string{"qualityassurance", "staging", "production", "an-environment-with-no-config-file"} {
		t.Run(environment, func(t *testing.T) {
			t.Setenv("ENVIRONMENT", environment)
			t.Setenv("SECRETS_MOUNT_PATH", t.TempDir())

			cfg, err := config.LoadConfig()
			if err != nil {
				t.Fatalf("cannot load the %s configuration: %v", environment, err)
			}

			if len(cfg.CORSAllowedOrigins) != 0 {
				t.Errorf("the %s configuration lists the websites %v, expected none", environment, cfg.CORSAllowedOrigins)
			}
		})
	}
}

// The sample route answers anyone, so its reply leaves out the website list: it
// would tell anyone which websites the app trusts.
func TestSampleReply_LeavesOutTheWebsiteList_WhenAWebsiteIsListed(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	t.Cleanup(func() { gin.SetMode(gin.TestMode) })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := &config.Config{Environment: "development", Port: "8080", CORSAllowedOrigins: []string{"https://app.example.com"}}
	router := newRouter(cfg, logger, health.NewTester(logger), databasecheck.New("", logger, tracenoop.NewTracerProvider()))

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/hello", nil))

	if response.Code != http.StatusOK {
		t.Fatalf("expected the sample route to answer 200, got %d", response.Code)
	}
	if body := response.Body.String(); strings.Contains(body, "app.example.com") || strings.Contains(body, "cors_allowed_origins") {
		t.Errorf("the sample reply names the website list:\n%s", body)
	}
}
