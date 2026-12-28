package opentelemetry

import (
	"context"
	"testing"

	"azugo.io/azugo"
	"azugo.io/core/http"
	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

func startSpanApp(t *testing.T, sr *tracetest.SpanRecorder) (*azugo.TestApp, trace.Tracer) {
	t.Helper()

	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	opts := []Option{TracerProvider(tp)}

	app := azugo.NewTestApp()
	app.Instrumentation(instr(opts...))
	app.Use(logRequest)
	app.Use(tracingMiddleware(opts...))

	return app, tp.Tracer("test")
}

// TestStartSpanChild verifies a span created with StartSpan is recorded as a
// child of the request span.
func TestStartSpanChild(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	app, tr := startSpanApp(t, sr)

	app.Start(t)
	defer app.Stop()

	app.Get("/work", func(ctx *azugo.Context) {
		_, span := StartSpan(ctx, tr, "custom")
		span.End()

		ctx.StatusCode(http.StatusNoContent)
	})

	resp, err := app.TestClient().Get("/work")
	defer fasthttp.ReleaseResponse(resp)
	qt.Assert(t, qt.IsNil(err))

	ended := sr.Ended()
	qt.Assert(t, qt.HasLen(ended, 2))

	var server, custom sdktrace.ReadOnlySpan

	for _, s := range ended {
		if s.Name() == "custom" {
			custom = s
		} else {
			server = s
		}
	}

	qt.Assert(t, qt.IsNotNil(server))
	qt.Assert(t, qt.IsNotNil(custom))
	qt.Check(t, qt.Equals(custom.Parent().SpanID(), server.SpanContext().SpanID()))
}

// TestStartSpanSkipDrops verifies a StartSpan span is dropped together with the
// request when the handler opts out of tracing after creating it.
func TestStartSpanSkipDrops(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	app, tr := startSpanApp(t, sr)

	app.Start(t)
	defer app.Stop()

	app.Get("/healthz", func(ctx *azugo.Context) {
		_, span := StartSpan(ctx, tr, "custom")
		span.End()

		ctx.SkipRequestLog()
		ctx.StatusCode(http.StatusNoContent)
	})

	resp, err := app.TestClient().Get("/healthz")
	defer fasthttp.ReleaseResponse(resp)
	qt.Assert(t, qt.IsNil(err))

	qt.Check(t, qt.HasLen(sr.Ended(), 0))
}

// requestError returns its request-derived message without copying it.
type requestError struct {
	msg string
}

func (e requestError) Error() string {
	return e.msg
}

// TestSpanErrorsHoldNoRequestBytes verifies that a failed instrumentation span keeps no views of the reused request buffers.
func TestSpanErrorsHoldNoRequestBytes(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	app := skipApp(t, sr)

	app.Start(t)
	defer app.Stop()

	var aliases []string

	app.Get("/page", func(ctx *azugo.Context) {
		ctx.App().Instrumenter().Observe(ctx, templRenderOp, "home.page")(requestError{ctx.UserAgent()})

		aliases = azugo.RequestAliases(ctx, sr.Started())

		ctx.StatusCode(http.StatusNoContent)
	})

	client := app.TestClient()

	resp, err := client.Get("/page", client.WithHeader(http.HeaderUserAgent, "client/1"))
	defer fasthttp.ReleaseResponse(resp)
	qt.Assert(t, qt.IsNil(err))

	qt.Check(t, qt.HasLen(aliases, 0))

	var render sdktrace.ReadOnlySpan

	for _, s := range sr.Ended() {
		if s.SpanKind() == trace.SpanKindInternal {
			render = s
		}
	}

	qt.Assert(t, qt.IsNotNil(render))
	qt.Check(t, qt.Equals(render.Status().Code, codes.Error))
	qt.Check(t, qt.Equals(render.Status().Description, "client/1"))
	qt.Assert(t, qt.HasLen(render.Events(), 1))

	event := render.Events()[0]
	qt.Check(t, qt.Equals(event.Name, semconv.ExceptionEventName))

	attrs := attribute.NewSet(event.Attributes...)

	typ, _ := attrs.Value(semconv.ExceptionTypeKey)
	qt.Check(t, qt.Equals(typ.AsString(), "azugo.io/opentelemetry.requestError"))

	msg, _ := attrs.Value(semconv.ExceptionMessageKey)
	qt.Check(t, qt.Equals(msg.AsString(), "client/1"))

	stack, _ := attrs.Value(semconv.ExceptionStacktraceKey)
	qt.Check(t, qt.StringContains(stack.AsString(), "goroutine"))
}
