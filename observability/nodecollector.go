package observability

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

// The shard's node collector. A shard that names one (AWS today) runs an OpenTelemetry
// collector for customer apps only, at http://customer-apps-collector.monitoring:4317. It
// takes traces and log lines over OTLP gRPC, and only over gRPC, and writes each app's
// records to that app's own store, which the portal's Logs page reads (decision MC-D4, plan
// step 1533). It takes no figures, so none go to it. The chart names it with
// nodeCollectorEndpoint in the values files, written into OTEL_EXPORTER_OTLP_ENDPOINT with
// OTEL_EXPORTER_OTLP_PROTOCOL=grpc beside it.

const (
	// nodeCollectorProtocol is the OTEL_EXPORTER_OTLP_PROTOCOL the chart sets beside the
	// node collector's address. The collector beside the app takes OTLP over HTTP, and the
	// chart gives its address alone.
	nodeCollectorProtocol = "grpc"
	// maxRecordsPerCall is the most log lines, or spans, sent in one call. The collector
	// refuses a call over 4 MB whole, and every record in it is lost. The libraries put 512
	// in one call by themselves, which a burst of errors with long stacks takes over 4 MB.
	// nodeCollectorLimits (sendablerecords.go) limit what each record holds.
	maxRecordsPerCall = 50
	// requestOperationAttribute is the name a record carries its request's name under. The
	// portal's Logs page finds and groups an app's records by it, by this exact name.
	requestOperationAttribute = "RequestOperation"
)

// SendsToNodeCollector says whether the pod's settings name the shard's node collector:
// an OTLP address with the gRPC protocol beside it. It is the one switch for everything in
// this file, and for the request's name the router keeps (newRouter in main.go).
func SendsToNodeCollector() bool {
	return os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" && os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL") == nodeCollectorProtocol
}

type requestOperationContextKey struct{}

// WithRequestOperation returns a context that carries the name of the request being
// served: its method and its route, such as GET /v1/orders/{id}. Every log line written
// and every outgoing call made with that context carries the name to the node collector,
// and so does the request's own span when it starts with it.
func WithRequestOperation(ctx context.Context, operation string) context.Context {
	return context.WithValue(ctx, requestOperationContextKey{}, operation)
}

// requestOperation returns the request's name a context carries, as the attribute the
// records carry it in, and whether it carries one.
func requestOperation(ctx context.Context) (attribute.KeyValue, bool) {
	operation, carried := ctx.Value(requestOperationContextKey{}).(string)
	return attribute.String(requestOperationAttribute, operation), carried
}

// initNodeCollector sends the app's traces and log lines to the node collector at endpoint
// over gRPC. The traces: the server span of each request (otelgin, in main.go) and a
// client span for each outgoing call. A call made with http.DefaultClient (http.Get,
// http.Post, http.DefaultClient.Do) gets its client span here; the database check records
// its query's span with the returned OutgoingCalls. The log lines: every line the logger
// writes (logging.go), which still go to stdout and the files too. Nothing goes to the
// collector beside the app, and no figure leaves over OTLP.
//
// The connections are made in the background: Init never waits for the collector, and a
// collector that does not answer never holds up a request. Spans and log lines wait in a
// queue each and leave in batches from goroutines of their own, so such a collector only
// fills the queues, which then drop records: the newest spans, the oldest lines.
func initNodeCollector(ctx context.Context, endpoint string, res *resource.Resource, logger *slog.Logger) (Telemetry, error) {
	// An http:// address is sent to without TLS, as the node collector's Service inside
	// the cluster takes it.
	spanExporter, err := otlptracegrpc.New(ctx, otlptracegrpc.WithEndpointURL(endpoint))
	if err != nil {
		return newTelemetryThatSendsNothing(), err
	}

	lineExporter, err := otlploggrpc.New(ctx, otlploggrpc.WithEndpointURL(endpoint))
	if err != nil {
		_ = spanExporter.Shutdown(ctx)
		return newTelemetryThatSendsNothing(), err
	}

	tracerProvider := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(requestNamingSpanProcessor{
			SpanProcessor: sdktrace.NewBatchSpanProcessor(
				queryTextRemovingExporter{SpanExporter: sendableSpanExporter{SpanExporter: spanExporter, limits: nodeCollectorLimits}},
				sdktrace.WithMaxExportBatchSize(maxRecordsPerCall),
			),
		}),
		sdktrace.WithResource(res),
		// Every trace is kept, as CommonLayer does (the owner's choice of 6 Nov 2026),
		// whatever a caller's trace context says.
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	otel.SetTracerProvider(tracerProvider)

	loggerProvider := sdklog.NewLoggerProvider(
		sdklog.WithProcessor(requestNamingLineProcessor{
			Processor: sendableLineProcessor{
				Processor: sdklog.NewBatchProcessor(lineExporter, sdklog.WithExportMaxBatchSize(maxRecordsPerCall)),
				limits:    nodeCollectorLimits,
			},
		}),
		sdklog.WithResource(res),
	)
	// Installed globally so otelslog.NewHandler (logging.go) sends to it.
	otel.SetLoggerProvider(loggerProvider)

	// W3C trace context, read from a caller's request and written on each outgoing
	// call, so a call between two apps reads as one trace.
	otel.SetTextMapPropagator(propagation.TraceContext{})

	// Each call made with http.DefaultClient gets its client span. No figures: the node
	// collector takes none.
	http.DefaultClient.Transport = otelhttp.NewTransport(http.DefaultClient.Transport,
		otelhttp.WithTracerProvider(tracerProvider),
		otelhttp.WithMeterProvider(metricnoop.NewMeterProvider()),
	)

	if logger != nil {
		logger.Info("OpenTelemetry initialised (traces and log lines over OTLP gRPC to the shard's node collector)")
	}

	shutdown := func(ctx context.Context) error {
		shutdownCtx, cancel := context.WithTimeout(ctx, shutdownTimeLimit)
		defer cancel()
		return errors.Join(
			tracerProvider.Shutdown(shutdownCtx),
			loggerProvider.Shutdown(shutdownCtx),
		)
	}
	return Telemetry{Shutdown: shutdown, LogsExported: true, OutgoingCalls: tracerProvider}, nil
}

// requestNamingLineProcessor writes the name of the request being served on each log line
// sent to the node collector. It is on the line itself even when the logger writes its own
// attributes under a group (WithGroup), because the Logs page looks for it there. The
// console and the files do not carry it.
type requestNamingLineProcessor struct {
	sdklog.Processor
}

func (processor requestNamingLineProcessor) OnEmit(ctx context.Context, line *sdklog.Record) error {
	if operation, served := requestOperation(ctx); served {
		line.AddAttributes(operation)
	}
	return processor.Processor.OnEmit(ctx, line)
}

// requestNamingSpanProcessor writes the name of the request being served on two kinds of
// span as they start: the request's own and that of each outgoing call. Any other span
// keeps only what its code gives it.
type requestNamingSpanProcessor struct {
	sdktrace.SpanProcessor
}

func (processor requestNamingSpanProcessor) OnStart(ctx context.Context, span sdktrace.ReadWriteSpan) {
	kind := span.SpanKind()
	operation, served := requestOperation(ctx)
	if served && (kind == trace.SpanKindServer || kind == trace.SpanKindClient) {
		span.SetAttributes(operation)
	}
	processor.SpanProcessor.OnStart(ctx, span)
}

// queryTextRemovingExporter hands the node collector each span with its address
// (url.full) cut at the question mark, so no record holds query text (platform guide
// section 7): the HTTP client's spans record the whole address a call was made to,
// written after the span starts, and a question can carry a key or a person's details.
type queryTextRemovingExporter struct {
	sdktrace.SpanExporter
}

func (exporter queryTextRemovingExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	cut := make([]sdktrace.ReadOnlySpan, len(spans))
	for index, span := range spans {
		cut[index] = spanWithoutQueryText{ReadOnlySpan: span}
	}
	return exporter.SpanExporter.ExportSpans(ctx, cut)
}

// spanWithoutQueryText is one ended span as the collector receives it: the same span,
// its address cut at the question mark.
type spanWithoutQueryText struct {
	sdktrace.ReadOnlySpan
}

func (span spanWithoutQueryText) Attributes() []attribute.KeyValue {
	recorded := span.ReadOnlySpan.Attributes()
	attributes := make([]attribute.KeyValue, len(recorded))
	for index, pair := range recorded {
		attributes[index] = pair
		if pair.Key != semconv.URLFullKey {
			continue
		}
		if address, _, hasQuestion := strings.Cut(pair.Value.AsString(), "?"); hasQuestion {
			attributes[index] = semconv.URLFull(address)
		}
	}
	return attributes
}
