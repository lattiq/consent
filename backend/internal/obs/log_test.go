package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

func TestLoggerStampsContextIDs(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log, err := NewLogger(&buf, LogOptions{Level: "debug", Service: "consent", Version: "v1", Environment: "test"})
	if err != nil {
		t.Fatal(err)
	}
	tid, _ := trace.TraceIDFromHex("0102030405060708090a0b0c0d0e0f10")
	sid, _ := trace.SpanIDFromHex("0102030405060708")
	ctx := trace.ContextWithSpanContext(WithRequestID(context.Background(), "req-1"),
		trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled}))
	log.DebugContext(ctx, "api.Server request completed")
	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"service.name": "consent", "service.version": "v1", "deployment.environment.name": "test", "request_id": "req-1",
		"trace_id": tid.String(), "span_id": sid.String()}
	for k, v := range want {
		if rec[k] != v {
			t.Errorf("%s = %v, want %s", k, rec[k], v)
		}
	}
}

func TestLoggerWithoutContextIDs(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log, _ := NewLogger(&buf, LogOptions{Service: "consent", Version: "v1"})
	log.InfoContext(context.Background(), "x")
	for _, k := range []string{"request_id", "trace_id", "span_id", "deployment.environment"} {
		if strings.Contains(buf.String(), k) {
			t.Errorf("record has %s: %s", k, buf.String())
		}
	}
}

func TestLevelAndFormat(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log, err := NewLogger(&buf, LogOptions{Level: "warn", Format: "text", Service: "consent", Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	log.Info("hidden")
	log.Warn("shown")
	if s := buf.String(); strings.Contains(s, "hidden") || !strings.Contains(s, "level=WARN") {
		t.Errorf("output = %q", s)
	}
	for _, o := range []LogOptions{{Level: "loud"}, {Format: "xml"}} {
		if _, err := NewLogger(&buf, o); err == nil {
			t.Errorf("%+v: want an error", o)
		}
	}
}
