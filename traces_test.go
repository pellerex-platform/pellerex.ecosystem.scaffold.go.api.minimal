package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"RepoUniqueNormalisedIdentifier/config"
	"RepoUniqueNormalisedIdentifier/databasecheck"
	"RepoUniqueNormalisedIdentifier/health"
	"RepoUniqueNormalisedIdentifier/observability"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	tracev1 "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc"
)

// standInNodeCollector stands in for the shard's node collector: an OTLP receiver of
// traces and log lines over gRPC, the one protocol the node collector takes. It keeps
// every batch it was sent, and counts the connections made to it. Like the real one it
// refuses a call over 4 MB whole: that is the most a gRPC server takes when not told
// otherwise.
type standInNodeCollector struct {
	collectortrace.UnimplementedTraceServiceServer
	address     string
	mu          sync.Mutex
	batches     []*collectortrace.ExportTraceServiceRequest
	lineBatches []*collectorlogs.ExportLogsServiceRequest
	connections int
	// refusesLines makes it keep the lines it is sent and then answer that it refused
	// them.
	refusesLines bool
}

func newStandInNodeCollector(t *testing.T) *standInNodeCollector {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("cannot listen on a local port: %v", err)
	}
	collector := &standInNodeCollector{address: listener.Addr().String()}
	server := grpc.NewServer()
	collectortrace.RegisterTraceServiceServer(server, collector)
	collectorlogs.RegisterLogsServiceServer(server, standInLineReceiver{collector: collector})
	go func() { _ = server.Serve(&countingListener{Listener: listener, collector: collector}) }()
	t.Cleanup(server.Stop)
	return collector
}

func (collector *standInNodeCollector) Export(_ context.Context, batch *collectortrace.ExportTraceServiceRequest) (*collectortrace.ExportTraceServiceResponse, error) {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	collector.batches = append(collector.batches, batch)
	return &collectortrace.ExportTraceServiceResponse{}, nil
}

// spans returns every span it was sent, each with the resource it came under.
func (collector *standInNodeCollector) spans() []receivedSpan {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	var spans []receivedSpan
	for _, batch := range collector.batches {
		for _, resourceSpans := range batch.ResourceSpans {
			for _, scopeSpans := range resourceSpans.ScopeSpans {
				for _, span := range scopeSpans.Spans {
					spans = append(spans, receivedSpan{span: span, resource: resourceSpans.Resource.GetAttributes()})
				}
			}
		}
	}
	return spans
}

func (collector *standInNodeCollector) connectionsMade() int {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	return collector.connections
}

// countingListener counts the connections its collector takes.
type countingListener struct {
	net.Listener
	collector *standInNodeCollector
}

func (listener *countingListener) Accept() (net.Conn, error) {
	connection, err := listener.Listener.Accept()
	if err == nil {
		listener.collector.mu.Lock()
		listener.collector.connections++
		listener.collector.mu.Unlock()
	}
	return connection, err
}

// receivedSpan is one span the stand-in was sent, with its resource's attributes.
type receivedSpan struct {
	span     *tracev1.Span
	resource []*commonv1.KeyValue
}

// spanOfKind returns the one received span of the given kind.
func spanOfKind(t *testing.T, spans []receivedSpan, kind tracev1.Span_SpanKind) receivedSpan {
	t.Helper()
	var found []receivedSpan
	for _, span := range spans {
		if span.span.Kind == kind {
			found = append(found, span)
		}
	}
	if len(found) != 1 {
		t.Fatalf("expected one %s span, the collector was sent %d of %d spans", kind, len(found), len(spans))
	}
	return found[0]
}

// stringAttribute returns the value of one string attribute, or "" when it is absent.
func stringAttribute(attributes []*commonv1.KeyValue, key string) string {
	for _, attribute := range attributes {
		if attribute.Key == key {
			return attribute.Value.GetStringValue()
		}
	}
	return ""
}

// keepGlobalTelemetry puts back, once the test ends, what Init changes for the whole
// process: the tracer provider, the trace context reader and writer, and the
// default HTTP client's transport.
func keepGlobalTelemetry(t *testing.T) {
	t.Helper()
	tracerProvider, propagator, transport := otel.GetTracerProvider(), otel.GetTextMapPropagator(), http.DefaultClient.Transport
	loggerProvider, meterProvider := otel.GetLoggerProvider(), otel.GetMeterProvider()
	// Each is put back only when Init changed it: setting one to its own value makes
	// OpenTelemetry write an error line.
	t.Cleanup(func() {
		if otel.GetTracerProvider() != tracerProvider {
			otel.SetTracerProvider(tracerProvider)
		}
		if otel.GetTextMapPropagator() != propagator {
			otel.SetTextMapPropagator(propagator)
		}
		if otel.GetLoggerProvider() != loggerProvider {
			otel.SetLoggerProvider(loggerProvider)
		}
		if otel.GetMeterProvider() != meterProvider {
			otel.SetMeterProvider(meterProvider)
		}
		http.DefaultClient.Transport = transport
	})
}

// questionText is the query text of every address in the tests, which no record may
// hold: a question can carry a key or a person's details.
const questionText = "tezt-email=someone%40example.com"

// callsOutPath is a route the tests add to the real router: it calls the address in
// its target parameter with http.DefaultClient, as an app's own code would.
const callsOutPath = "/v1/tezt-calls-out"

// newRouterWithTelemetry starts the app's telemetry as main does, in the staging
// environment, and returns the real router with the route that calls out. The app's log
// level is error.
func newRouterWithTelemetry(t *testing.T) (*gin.Engine, observability.Telemetry) {
	t.Helper()
	router, telemetry, _ := newAppWithTelemetry(t, "error")
	return router, telemetry
}

// newAppWithTelemetry does the same at the given log level, and also returns the app's
// logger.
func newAppWithTelemetry(t *testing.T, logLevel string) (*gin.Engine, observability.Telemetry, *slog.Logger) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	keepGlobalTelemetry(t)

	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	telemetry, err := observability.Init(context.Background(), observability.Config{
		ServiceName:              serviceName,
		ServiceVersion:           serviceVersion,
		Environment:              "staging",
		AppInsightsConnectionStr: "<azure-app-insights-connection-string-in-staging>",
		Logger:                   quiet,
	})
	if err != nil {
		t.Fatalf("the telemetry did not start: %v", err)
	}

	logger, closeLogger := observability.NewLogger(observability.LogConfig{Level: logLevel, ServiceName: serviceName, Environment: "staging", OTelEnabled: telemetry.LogsExported})
	t.Cleanup(closeLogger)
	healthTester := health.NewTester(logger)
	healthTester.Test(context.Background())

	cfg := &config.Config{Environment: "staging", Port: "8080", LogLevel: logLevel}
	router := newRouter(cfg, logger, healthTester, databasecheck.New("", logger, telemetry.OutgoingCalls))
	router.GET(callsOutPath, func(c *gin.Context) {
		request, _ := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, c.Query("target"), nil)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			c.Status(http.StatusBadGateway)
			return
		}
		response.Body.Close()
		c.Status(response.StatusCode)
	})
	return router, telemetry, logger
}

// On a shard that names its node collector, one request through the app sends the
// collector, over gRPC, the request's server span and a client span for the call it
// made out, as one trace under the app's own name and environment, with no query
// text in either. The called service is handed the trace, so a call between two apps
// reads as one trace.
func TestRequestAndItsOutgoingCall_ReachTheNodeCollectorOverGRPC_WhenTheShardNamesOne(t *testing.T) {
	collector := newStandInNodeCollector(t)
	var handedTrace string
	called := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handedTrace = r.Header.Get("traceparent")
	}))
	t.Cleanup(called.Close)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+collector.address)
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")

	router, telemetry := newRouterWithTelemetry(t)
	recorder := httptest.NewRecorder()
	target := called.URL + "/orders?" + questionText
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, callsOutPath+"?"+questionText+"&target="+url.QueryEscape(target), nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("the request answered %d, expected 200", recorder.Code)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("the telemetry did not send what it held: %v", err)
	}

	spans := collector.spans()
	server := spanOfKind(t, spans, tracev1.Span_SPAN_KIND_SERVER)
	client := spanOfKind(t, spans, tracev1.Span_SPAN_KIND_CLIENT)
	for _, span := range []receivedSpan{server, client} {
		if name := stringAttribute(span.resource, "service.name"); name != serviceName {
			t.Errorf("the %s span carries the service name %q, expected %q", span.span.Kind, name, serviceName)
		}
		if environment := stringAttribute(span.resource, "deployment.environment"); environment != "staging" {
			t.Errorf("the %s span carries the environment %q, expected staging", span.span.Kind, environment)
		}
	}
	if string(client.span.TraceId) != string(server.span.TraceId) || string(client.span.ParentSpanId) != string(server.span.SpanId) {
		t.Error("the outgoing call's span is not a child of its request's span")
	}
	if host := stringAttribute(client.span.Attributes, "server.address"); host != "127.0.0.1" {
		t.Errorf("the outgoing call's span names the host %q, expected the called service's 127.0.0.1", host)
	}
	if address := stringAttribute(client.span.Attributes, "url.full"); address != called.URL+"/orders" {
		t.Errorf("the outgoing call's span records the address %q, expected %q, up to the question mark", address, called.URL+"/orders")
	}
	for _, span := range spans {
		if text := fmt.Sprint(span.span.Name, span.span.Attributes); strings.Contains(text, questionText) {
			t.Errorf("the %s span holds query text: %s", span.span.Kind, text)
		}
	}
	if handed := "00-" + hex.EncodeToString(server.span.TraceId) + "-"; !strings.HasPrefix(handedTrace, handed) {
		t.Errorf("the called service was not handed the trace, its traceparent header was %q", handedTrace)
	}
}

// On a shard that names no node collector (every Azure shard), the app keeps today's
// path: its traces, figures and logs go over HTTP to the collector beside it, no gRPC
// exporter starts and no connection to a node collector is tried, and its outgoing
// calls record no client span.
func TestTracesGoToTheCollectorBesideTheAppAsBefore_WhenTheShardNamesNoNodeCollector(t *testing.T) {
	nodeCollector := newStandInNodeCollector(t)
	var mu sync.Mutex
	sentTo := map[string]int{}
	besideTheApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sentTo[r.URL.Path]++
		mu.Unlock()
	}))
	t.Cleanup(besideTheApp.Close)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", besideTheApp.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")
	// The image builder sets this in every step of a build, and it wins over the address above.
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	transportBefore := http.DefaultClient.Transport

	router, telemetry := newRouterWithTelemetry(t)
	if !telemetry.LogsExported {
		t.Error("the logs no longer go to the collector beside the app")
	}
	if http.DefaultClient.Transport != transportBefore {
		t.Error("the default HTTP client was changed, so outgoing calls would record client spans")
	}
	_, span := telemetry.OutgoingCalls.Tracer("tezt").Start(context.Background(), "tezt")
	if span.IsRecording() {
		t.Error("the outgoing calls' tracer records spans, which would reach Application Insights")
	}

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/hello", nil))
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("the telemetry did not send what it held: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if sentTo["/v1/traces"] == 0 {
		t.Errorf("the request's trace did not reach the collector beside the app, it was sent %v", sentTo)
	}
	if made := nodeCollector.connectionsMade(); made != 0 {
		t.Errorf("%d connections were made to a node collector the shard does not name", made)
	}
}

// A node collector that takes the connection and never answers never slows or fails
// a request: the spans and the log lines wait in queues the requests never wait on. A
// pod that stops still stops within the time it gives the telemetry.
func TestRequestsAnswerAtOnce_WhenTheNodeCollectorDoesNotAnswer(t *testing.T) {
	silent := newSilentListener(t)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+silent)
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")
	router, telemetry, _ := newAppWithTelemetry(t, "info")

	// More requests than the span queue and the line queue hold (2048 each), so the full
	// queues are passed too: each request makes one span and two lines.
	var slowest time.Duration
	for range 3000 {
		started := time.Now()
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/hello", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("a request answered %d while the node collector did not answer, expected 200", recorder.Code)
		}
		slowest = max(slowest, time.Since(started))
	}
	if slowest > time.Second {
		t.Errorf("the slowest request took %v while the node collector did not answer", slowest)
	}

	stopping, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	started := time.Now()
	_ = telemetry.Shutdown(stopping)
	if took := time.Since(started); took > 2*time.Second {
		t.Errorf("stopping the telemetry took %v with a node collector that does not answer", took)
	}
}

// newSilentListener returns the address of a local listener that takes connections
// and never answers, as a collector that hangs does.
func newSilentListener(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("cannot listen on a local port: %v", err)
	}
	var mu sync.Mutex
	var taken []net.Conn
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			taken = append(taken, connection)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, connection := range taken {
			connection.Close()
		}
	})
	return listener.Addr().String()
}

// An app given neither a monitoring connection nor a collector address, as on a
// developer's machine, sends nothing: no logs pipeline, no client spans, and nothing
// to stop.
func TestAppSendsNothing_WhenGivenNeitherAMonitoringConnectionNorACollectorAddress(t *testing.T) {
	keepGlobalTelemetry(t)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")
	transportBefore := http.DefaultClient.Transport

	telemetry, err := observability.Init(context.Background(), observability.Config{ServiceName: serviceName, Environment: "development"})
	if err != nil {
		t.Fatalf("the telemetry did not start: %v", err)
	}

	if telemetry.LogsExported {
		t.Error("the logs pipeline is up with nowhere to send to")
	}
	if _, span := telemetry.OutgoingCalls.Tracer("tezt").Start(context.Background(), "tezt"); span.IsRecording() {
		t.Error("the outgoing calls' tracer records spans with nowhere to send them")
	}
	if http.DefaultClient.Transport != transportBefore {
		t.Error("the default HTTP client was changed")
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Errorf("stopping telemetry that sends nothing failed: %v", err)
	}
}
