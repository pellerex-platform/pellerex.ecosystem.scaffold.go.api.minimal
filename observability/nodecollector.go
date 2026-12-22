package observability

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
)

// The shard's node collector. On a shard that names one (AWS today), every machine of
// the cluster runs an OpenTelemetry collector that takes traces over OTLP gRPC on port
// 4317, and only over gRPC, and sends them to the cloud's own store (X-Ray on AWS,
// decision MC-D4). It refuses log lines from an app without a log group of its own and
// takes no figures, so only traces go to it. The chart names it with
// nodeCollectorEndpoint in the values files, written into OTEL_EXPORTER_OTLP_ENDPOINT
// with OTEL_EXPORTER_OTLP_PROTOCOL=grpc beside it.

// nodeCollectorProtocol is the OTEL_EXPORTER_OTLP_PROTOCOL the chart sets beside the
// node collector's address. The collector beside the app takes OTLP over HTTP, and the
// chart gives its address alone.
const nodeCollectorProtocol = "grpc"

// namesNodeCollector says whether the pod's settings name the shard's node collector:
// an OTLP address with the gRPC protocol beside it.
func namesNodeCollector(endpoint string) bool {
	return endpoint != "" && os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL") == nodeCollectorProtocol
}

// initNodeCollectorTraces sends the app's traces, and only its traces, to the node
// collector at endpoint over gRPC: the server span of each request (otelgin, in main.go)
// and a client span for each outgoing call. A call made with http.DefaultClient
// (http.Get, http.Post, http.DefaultClient.Do) gets its client span here; the database
// check records its query's span with the returned OutgoingCalls. Nothing goes to the
// collector beside the app, and no log line or figure leaves over OTLP: log lines still
// go to stdout and the files.
//
// The connection is made in the background: Init never waits for the collector, and a
// collector that does not answer never holds up a request (see WithBatcher below).
func initNodeCollectorTraces(ctx context.Context, endpoint string, res *resource.Resource, logger *slog.Logger) (Telemetry, error) {
	// An http:// address is sent to without TLS, as the node collector's Service inside
	// the cluster takes it.
	exporter, err := otlptracegrpc.New(ctx, otlptracegrpc.WithEndpointURL(endpoint))
	if err != nil {
		return newTelemetryThatSendsNothing(), err
	}

	tracerProvider := sdktrace.NewTracerProvider(
		// Ended spans wait in a queue and leave in batches from a goroutine of their own,
		// so a collector that does not answer only fills the queue, whose newest spans are
		// then dropped, and never holds up or fails a request.
		sdktrace.WithBatcher(queryTextRemovingExporter{SpanExporter: exporter}),
		sdktrace.WithResource(res),
		// Every trace is kept, as CommonLayer does (the owner's choice of 6 Nov 2026),
		// whatever a caller's trace context says.
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	otel.SetTracerProvider(tracerProvider)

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
		logger.Info("OpenTelemetry initialised (traces over OTLP gRPC to the shard's node collector)")
	}

	shutdown := func(ctx context.Context) error {
		shutdownCtx, cancel := context.WithTimeout(ctx, shutdownTimeLimit)
		defer cancel()
		return tracerProvider.Shutdown(shutdownCtx)
	}
	return Telemetry{Shutdown: shutdown, OutgoingCalls: tracerProvider}, nil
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
