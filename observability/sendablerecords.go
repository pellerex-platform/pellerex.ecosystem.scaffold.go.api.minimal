package observability

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
)

// Every log line and every span sent to the shard's node collector goes through this file
// on its way out, so that no record can lose the others it is sent with:
//
//   - A long value is cut (recordLimits), because the collector refuses a call over 4 MB
//     whole.
//   - Bytes that are no UTF-8 are replaced. The library refuses to send a call that holds
//     any, and all its records are lost with it. One request for an address such as
//     /v1/%ff, which any caller can make, would be enough.

// recordLimits is the most bytes the values of one record are sent with, as UTF-8 and with
// the mark of a cut value included.
type recordLimits struct {
	// longText is the limit of a line's text and of an exception.stacktrace.
	longText int
	// value is the limit of any other one value.
	value int
}

// nodeCollectorLimits, with maxRecordsPerCall, keep a call to the node collector under the
// 4 MB it takes. They are the same in all five API templates (plan step 1534). One rare case
// can still go over, and is accepted: 50 records that each hold a full text, a full stack
// and five more values at their limit.
var nodeCollectorLimits = recordLimits{longText: 32_768, value: 4_096}

// cutMark ends every value that was cut.
const cutMark = "[cut]"

// sendableLineProcessor makes each log line sendable before it waits in the next
// processor's queue, so a long line does not hold its whole text in memory while the
// collector is slow. The console and the files keep the line as it was written.
type sendableLineProcessor struct {
	sdklog.Processor
	limits recordLimits
}

func (processor sendableLineProcessor) OnEmit(ctx context.Context, line *sdklog.Record) error {
	line.SetBody(sendableValue(line.Body(), processor.limits.longText))

	attributes := make([]attribute.KeyValue, 0, line.AttributesLen())
	line.WalkAttributes(func(pair attribute.KeyValue) bool {
		attributes = append(attributes, processor.limits.sendableAttribute(pair))
		return true
	})
	line.SetAttributes(attributes...)

	return processor.Processor.OnEmit(ctx, line)
}

// sendableSpanExporter hands the next exporter each span as a sendableSpan.
type sendableSpanExporter struct {
	sdktrace.SpanExporter
	limits recordLimits
}

func (exporter sendableSpanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	sendable := make([]sdktrace.ReadOnlySpan, len(spans))
	for index, span := range spans {
		sendable[index] = sendableSpan{ReadOnlySpan: span, limits: exporter.limits}
	}
	return exporter.SpanExporter.ExportSpans(ctx, sendable)
}

// sendableSpan is one ended span as it is sent: the same span, with every text in it
// whole UTF-8 and within its limit.
type sendableSpan struct {
	sdktrace.ReadOnlySpan
	limits recordLimits
}

func (span sendableSpan) Name() string {
	return sendableText(span.ReadOnlySpan.Name(), span.limits.value)
}

func (span sendableSpan) Status() sdktrace.Status {
	status := span.ReadOnlySpan.Status()
	status.Description = sendableText(status.Description, span.limits.value)
	return status
}

func (span sendableSpan) Attributes() []attribute.KeyValue {
	return span.limits.sendableAttributes(span.ReadOnlySpan.Attributes())
}

// Events returns the span's events. An error recorded on the span is one of them, with its
// message and its stack.
func (span sendableSpan) Events() []sdktrace.Event {
	events := slices.Clone(span.ReadOnlySpan.Events())
	for index, event := range events {
		events[index].Name = sendableText(event.Name, span.limits.value)
		events[index].Attributes = span.limits.sendableAttributes(event.Attributes)
	}
	return events
}

func (span sendableSpan) Links() []sdktrace.Link {
	links := slices.Clone(span.ReadOnlySpan.Links())
	for index, link := range links {
		links[index].Attributes = span.limits.sendableAttributes(link.Attributes)
	}
	return links
}

func (limits recordLimits) sendableAttributes(attributes []attribute.KeyValue) []attribute.KeyValue {
	sendable := make([]attribute.KeyValue, len(attributes))
	for index, pair := range attributes {
		sendable[index] = limits.sendableAttribute(pair)
	}
	return sendable
}

func (limits recordLimits) sendableAttribute(pair attribute.KeyValue) attribute.KeyValue {
	limit := limits.value
	if pair.Key == semconv.ExceptionStacktraceKey {
		limit = limits.longText
	}
	return attribute.KeyValue{
		Key:   attribute.Key(sendableText(string(pair.Key), limits.value)),
		Value: sendableValue(pair.Value, limit),
	}
}

// sendableValue returns the value with its text whole and within the limit. A list or a
// group is one value: one that is too long, or that holds broken text, goes as its JSON
// text instead.
func sendableValue(value attribute.Value, limit int) attribute.Value {
	switch value.Type() {
	case attribute.EMPTY, attribute.BOOL, attribute.INT64, attribute.FLOAT64:
		return value
	case attribute.STRING:
		return attribute.StringValue(sendableText(value.AsString(), limit))
	}

	if text := value.String(); len(text) > limit || holdsBrokenText(value) {
		return attribute.StringValue(sendableText(text, limit))
	}
	return value
}

// sendableText returns the text in at most limit bytes of UTF-8. Bytes that are no UTF-8
// are replaced with the character Unicode keeps for that, and a text that is too long is
// cut between two characters and ends with the mark.
func sendableText(text string, limit int) string {
	text = strings.ToValidUTF8(text, string(utf8.RuneError))
	if len(text) <= limit {
		return text
	}

	end := limit - len(cutMark)
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + cutMark
}

// holdsBrokenText reports whether a text anywhere in a list or a group holds bytes that
// are no UTF-8.
func holdsBrokenText(value attribute.Value) bool {
	switch value.Type() {
	case attribute.STRING:
		return !utf8.ValidString(value.AsString())
	case attribute.STRINGSLICE:
		return slices.ContainsFunc(value.AsStringSlice(), func(text string) bool { return !utf8.ValidString(text) })
	case attribute.SLICE:
		return slices.ContainsFunc(value.AsSlice(), holdsBrokenText)
	case attribute.MAP:
		return slices.ContainsFunc(value.AsMap(), func(pair attribute.KeyValue) bool {
			return !utf8.ValidString(string(pair.Key)) || holdsBrokenText(pair.Value)
		})
	default:
		return false
	}
}
