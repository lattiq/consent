package obs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPServerUsesTheRouteTemplateNotTheURL(t *testing.T) {
	sr := recordSpans(t)
	tel := newTestTelemetry(t)
	h, err := NewHTTPServer(tel.MeterProvider())
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "http://consent.example:8080/v1/principals/SECRET-PERSON-77/events?cursor=SECRET-PERSON-77", nil)
	ctx, req := h.Begin(r, "/v1/principals/{principal}/events", "listEvents")
	if body := scrape(t, tel); !strings.Contains(body, `http_server_active_requests{http_request_method="GET",url_scheme="http"} 1`) {
		t.Errorf("request not active:\n%s", body)
	}
	req.End(ctx, 503)

	spans := sr.Ended()
	if len(spans) != 1 || spans[0].Name() != "GET /v1/principals/{principal}/events" || spans[0].SpanKind().String() != "server" ||
		spans[0].Status().Code.String() != "Error" {
		t.Fatalf("spans = %+v", spans)
	}
	got := map[string]string{}
	for _, a := range spans[0].Attributes() {
		got[string(a.Key)] = a.Value.String()
	}
	for k, v := range map[string]string{"http.request.method": "GET", "http.route": "/v1/principals/{principal}/events",
		"http.response.status_code": "503", "error.type": "503", "url.scheme": "http", "server.address": "consent.example",
		"server.port": "8080", "network.protocol.version": "1.1", "consent.operation": "listEvents"} {
		if got[k] != v {
			t.Errorf("span %s = %q, want %q", k, got[k], v)
		}
	}
	body := scrape(t, tel)
	want := `http_server_request_duration_seconds_count{error_type="503",http_request_method="GET",http_response_status_code="503",http_route="/v1/principals/{principal}/events",network_protocol_version="1.1",url_scheme="http"} 1`
	if !strings.Contains(body, want) {
		t.Errorf("metrics lack %s:\n%s", want, body)
	}
	if !strings.Contains(body, `http_server_active_requests{http_request_method="GET",url_scheme="http"} 0`) {
		t.Errorf("request still active:\n%s", body)
	}
	for _, a := range spans[0].Attributes() {
		if strings.Contains(a.Value.String(), "SECRET-PERSON") {
			t.Errorf("span attribute %s holds the URL", a.Key)
		}
	}
	if strings.Contains(body, "SECRET-PERSON") {
		t.Error("a metric label holds the URL")
	}
}

func TestHTTPServerUnmatchedRouteAndUnknownMethod(t *testing.T) {
	sr := recordSpans(t)
	tel := newTestTelemetry(t)
	h, _ := NewHTTPServer(tel.MeterProvider())
	ctx, req := h.Begin(httptest.NewRequest("BREW", "/coffee/SECRET-PERSON", nil), "", "unmatched")
	req.End(ctx, 404)
	if spans := sr.Ended(); len(spans) != 1 || spans[0].Name() != "HTTP" {
		t.Fatalf("spans = %+v", spans)
	}
	body := scrape(t, tel)
	if !strings.Contains(body, `http_server_request_duration_seconds_count{http_request_method="_OTHER",http_response_status_code="404",network_protocol_version="1.1",url_scheme="http"} 1`) {
		t.Errorf("unmatched request not recorded without a route:\n%s", body)
	}
	if strings.Contains(body, "BREW") || strings.Contains(body, "coffee") {
		t.Error("client-chosen method or path reached a metric label")
	}
}

func TestNilHTTPServerStillTraces(t *testing.T) {
	sr := recordSpans(t)
	var h *HTTPServer
	ctx, req := h.Begin(httptest.NewRequest(http.MethodPost, "/v1/checks", nil), "/v1/checks", "check")
	req.End(context.WithoutCancel(ctx), 200)
	if spans := sr.Ended(); len(spans) != 1 || spans[0].Name() != "POST /v1/checks" {
		t.Fatalf("spans = %+v", spans)
	}
}
