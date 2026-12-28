// Copyright 2026 Azugo
// SPDX-License-Identifier: Apache-2.0

package opentelemetry

import (
	"context"
	"testing"

	"azugo.io/azugo"
	"azugo.io/core/http"
	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
)

// withHostHeader sends host in the Host header while keeping the same keep-alive connection.
func withHostHeader(host string) azugo.TestClientOption {
	return func(_ *azugo.TestClient, r *fasthttp.Request) {
		r.UseHostHeader = true
		r.Header.SetHost(host)
	}
}

// TestRequestAttributesSurviveConnectionReuse verifies that later requests on the same connection don't corrupt span attributes.
func TestRequestAttributesSurviveConnectionReuse(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	app := azugo.NewTestApp()
	app.Use(logRequest)
	app.Use(tracingMiddleware(TracerProvider(tp)))

	app.Start(t)
	defer app.Stop()

	noContent := func(ctx *azugo.Context) {
		ctx.StatusCode(http.StatusNoContent)
	}

	app.Get("/items/{id}", noContent)
	app.Get("/items/{id}/details", noContent)
	app.Delete("/items/{id}", noContent)
	app.Handle("PROPFIND", "/items/{id}", noContent)
	app.Get("/healthz", func(ctx *azugo.Context) {
		ctx.SkipRequestLog()
		noContent(ctx)
	})

	type request struct {
		method    http.Method
		path      string
		host      string
		userAgent string
	}

	traced := []request{
		{http.MethodGet, "/items/42", "api.example", "client/1"},
		{http.MethodGet, "/items/42/details", "api.example.com", "client/22"},
		{"PROPFIND", "/items/42", "dav.example.com", "client/4444"},
		{http.MethodDelete, "/items/42", "admin.example.com", "client/333"},
	}

	// A single client reuses one connection and so the same server buffers.
	client := app.TestClient()

	send := func(r request) {
		t.Helper()

		resp, err := client.Call(r.method, r.path, nil,
			withHostHeader(r.host),
			client.WithHeader(http.HeaderUserAgent, r.userAgent),
		)
		qt.Assert(t, qt.IsNil(err))
		qt.Check(t, qt.Equals(resp.StatusCode(), http.StatusNoContent))
		fasthttp.ReleaseResponse(resp)
	}

	for _, r := range traced {
		send(r)
	}

	// An untraced request reuses the buffers once more before the export.
	send(request{http.MethodGet, "/healthz", "hc", "probe"})

	qt.Assert(t, qt.IsNil(tp.ForceFlush(context.Background())))

	spans := exp.GetSpans()
	qt.Assert(t, qt.HasLen(spans, len(traced)))

	for i, want := range traced {
		attrs := attribute.NewSet(spans[i].Attributes...)
		value := func(k attribute.Key) string {
			v, _ := attrs.Value(k)

			return v.AsString()
		}
		comment := qt.Commentf("%s %s", want.method, want.path)

		method := value(semconv.HTTPRequestMethodKey)
		if method == semconv.HTTPRequestMethodOther.Value.AsString() {
			method = value(semconv.HTTPRequestMethodOriginalKey)
		}

		qt.Check(t, qt.Equals(method, want.method.String()), comment)
		qt.Check(t, qt.Equals(value(semconv.URLPathKey), want.path), comment)
		qt.Check(t, qt.Equals(value(semconv.ServerAddressKey), want.host), comment)
		qt.Check(t, qt.Equals(value(semconv.UserAgentOriginalKey), want.userAgent), comment)
	}
}

func TestMiddlewareSetsTraceContext(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	app := azugo.NewTestApp()
	app.Use(logRequest)
	app.Use(tracingMiddleware(TracerProvider(tp)))

	app.Start(t)
	defer app.Stop()

	var traceID, spanID string

	app.Get("/traced", func(ctx *azugo.Context) {
		traceID = ctx.TraceID()
		spanID = ctx.SpanID()

		ctx.StatusCode(http.StatusNoContent)
	})

	client := app.TestClient()

	resp, err := client.Get("/traced")
	qt.Assert(t, qt.IsNil(err))
	qt.Check(t, qt.Equals(resp.StatusCode(), http.StatusNoContent))
	fasthttp.ReleaseResponse(resp)

	spans := exp.GetSpans()
	qt.Assert(t, qt.HasLen(spans, 1))
	qt.Check(t, qt.Equals(traceID, spans[0].SpanContext.TraceID().String()))
	qt.Check(t, qt.Equals(spanID, spans[0].SpanContext.SpanID().String()))
}

// TestSpansHoldNoRequestBytes verifies that ended spans keep no views of the reused request buffers.
func TestSpansHoldNoRequestBytes(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	var (
		ended   int
		aliases []string
	)

	app := azugo.NewTestApp()
	// The request is still live once the tracing middleware has ended its span.
	app.Use(func(next azugo.RequestHandler) azugo.RequestHandler {
		return func(ctx *azugo.Context) {
			next(ctx)

			spans := sr.Ended()
			ended = len(spans)
			aliases = azugo.RequestAliases(ctx, spans)
		}
	})
	app.Use(logRequest)
	app.Use(tracingMiddleware(TracerProvider(tp)))

	app.Start(t)
	defer app.Stop()

	app.Get("/items/{id}", func(ctx *azugo.Context) {
		ctx.StatusCode(http.StatusNoContent)
	})

	client := app.TestClient()

	resp, err := client.Get("/items/42",
		withHostHeader("api.example.com:8443"),
		client.WithQuery(map[string]any{"filter": "active"}),
		client.WithHeader(http.HeaderUserAgent, "client/1"),
		client.WithHeader(http.HeaderReferer, "https://example.com/list"),
		client.WithHeader("X-Forwarded-For", "203.0.113.7"),
		client.WithHeader("Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"),
		client.WithHeader("Tracestate", "vendor=value"),
		client.WithHeader("Baggage", "tenant=acme"),
	)
	qt.Assert(t, qt.IsNil(err))
	qt.Check(t, qt.Equals(resp.StatusCode(), http.StatusNoContent))
	fasthttp.ReleaseResponse(resp)

	qt.Check(t, qt.Equals(ended, 1))
	qt.Check(t, qt.HasLen(aliases, 0))
}
