package observability

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// The limits and the mark are written out here on purpose: the five API templates share
// them, so a change of one must fail a test.
const (
	longestText  = 32_768
	longestValue = 4_096
)

func TestText_IsCutBetweenTwoCharactersAndEndsWithTheMark_WhenItIsOverTheLimit(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		expected string
	}{
		{name: "at the limit it stays whole", text: strings.Repeat("a", 20), expected: strings.Repeat("a", 20)},
		{name: "one byte over it is cut, the mark inside the limit", text: strings.Repeat("a", 21), expected: strings.Repeat("a", 15) + "[cut]"},
		{name: "a two-byte character across the cut goes whole", text: strings.Repeat("a", 14) + strings.Repeat("é", 10), expected: strings.Repeat("a", 14) + "[cut]"},
		{name: "a four-byte character across the cut goes whole", text: strings.Repeat("a", 12) + strings.Repeat("😀", 10), expected: strings.Repeat("a", 12) + "[cut]"},
		{name: "broken bytes are replaced", text: "a\xffb", expected: "a\ufffdb"},
		{name: "a text that broken bytes take over the limit is cut", text: strings.Repeat("a\xff", 10), expected: strings.Repeat("a\ufffd", 3) + "a[cut]"},
		{name: "an empty text stays empty", text: "", expected: ""},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			sendable := sendableText(testCase.text, 20)

			if sendable != testCase.expected {
				t.Errorf("expected %q, got %q", testCase.expected, sendable)
			}
			if len(sendable) > 20 || !utf8.ValidString(sendable) {
				t.Errorf("%q has %d bytes, expected at most 20 of whole UTF-8", sendable, len(sendable))
			}
		})
	}
}

// A list or a group is one value: within its limit it keeps its shape, and over it it goes
// as its JSON text, cut like any other text.
func TestListOrGroup_GoesAsItsCutText_OnlyWhenItIsOverTheLimit(t *testing.T) {
	short := []attribute.Value{
		attribute.BoolValue(true),
		attribute.Int64Value(42),
		attribute.Float64Value(1.5),
		attribute.StringSliceValue([]string{"a", "b"}),
		attribute.Int64SliceValue([]int64{1, 2}),
		attribute.SliceValue(attribute.StringValue("a"), attribute.Int64Value(1)),
		attribute.MapValue(attribute.String("id", "a"), attribute.Int("rows", 3)),
		{},
	}
	for _, value := range short {
		if sendable := sendableValue(value, longestValue); sendable.Type() != value.Type() || sendable.String() != value.String() {
			t.Errorf("the short value %s became %s", value.String(), sendable.String())
		}
	}

	long := strings.Repeat("a", 3_000)
	for name, value := range map[string]attribute.Value{
		"a list of texts": attribute.StringSliceValue([]string{long, long}),
		"a list":          attribute.SliceValue(attribute.StringValue(long), attribute.StringValue(long)),
		"a group":         attribute.MapValue(attribute.String("first", long), attribute.String("second", long)),
		"a list in a group": attribute.MapValue(
			attribute.KeyValue{Key: "both", Value: attribute.StringSliceValue([]string{long, long})}),
	} {
		sendable := sendableValue(value, longestValue)
		if sendable.Type() != attribute.STRING || len(sendable.AsString()) != longestValue || !strings.HasSuffix(sendable.AsString(), "a[cut]") {
			t.Errorf("%s over the limit became %v with %d bytes, expected its text, cut at %d", name, sendable.Type(), len(sendable.String()), longestValue)
		}
	}
}

// Every text a span can carry is within its limit when it leaves: its name, why it
// failed, its attributes, and those of its events and links. A stack has the longer limit.
func TestSpan_LeavesWithEveryTextWithinItsLimit(t *testing.T) {
	sent := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(sendableSpanExporter{SpanExporter: sent, limits: nodeCollectorLimits}))
	long := strings.Repeat("a", 40_000)
	linked := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1}})

	_, span := provider.Tracer("tezt").Start(context.Background(), long,
		trace.WithAttributes(attribute.String("note", long)),
		trace.WithLinks(trace.Link{SpanContext: linked, Attributes: []attribute.KeyValue{attribute.String("note", long)}}))
	span.AddEvent(long, trace.WithAttributes(attribute.String("exception.message", long), attribute.String("exception.stacktrace", long)))
	span.SetStatus(codes.Error, long)
	span.End()

	left := sent.GetSpans()[0]
	for name, text := range map[string]string{
		"the name":               left.Name,
		"why it failed":          left.Status.Description,
		"an attribute":           left.Attributes[0].Value.AsString(),
		"a link's attribute":     left.Links[0].Attributes[0].Value.AsString(),
		"an event's name":        left.Events[0].Name,
		"an exception's message": left.Events[0].Attributes[0].Value.AsString(),
	} {
		if len(text) != longestValue || !strings.HasSuffix(text, "a[cut]") {
			t.Errorf("%s left with %d bytes, expected %d ending in the mark", name, len(text), longestValue)
		}
	}
	if stack := left.Events[0].Attributes[1].Value.AsString(); len(stack) != longestText || !strings.HasSuffix(stack, "a[cut]") {
		t.Errorf("the stack left with %d bytes, expected %d ending in the mark", len(stack), longestText)
	}
	if left.Status.Code != codes.Error || !left.Links[0].SpanContext.Equal(linked) {
		t.Errorf("the span lost its status or its link: %v %v", left.Status.Code, left.Links[0].SpanContext)
	}
}
