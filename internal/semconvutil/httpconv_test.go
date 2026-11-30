// Copyright 2026 Azugo
// SPDX-License-Identifier: Apache-2.0

//nolint:testpackage
package semconvutil

import (
	"testing"

	"azugo.io/azugo"
	"azugo.io/core/http"
	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
)

func TestHTTPRequestMethodAttr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		method http.Method
		want   attribute.KeyValue
	}{
		{"", semconv.HTTPRequestMethodGet},
		{http.MethodGet, semconv.HTTPRequestMethodGet},
		{http.MethodDelete, semconv.HTTPRequestMethodDelete},
		{http.MethodQuery, semconv.HTTPRequestMethodQuery},
		{"get", semconv.HTTPRequestMethodOther},
		{"PROPFIND", semconv.HTTPRequestMethodOther},
	}

	for _, tt := range tests {
		qt.Check(t, qt.Equals(httpRequestMethodAttr(tt.method), tt.want), qt.Commentf("method %q", tt.method))
	}
}

func TestHTTPServerRequestURLFull(t *testing.T) {
	app := azugo.NewTestApp()
	app.Config().Server.Path = "/app"
	app.Start(t)
	defer app.Stop()

	app.Get("/user", func(ctx *azugo.Context) {
		for _, attr := range HTTPServerRequest(ctx) {
			if attr.Key == semconv.URLFullKey {
				ctx.Text(attr.Value.AsString())
			}
		}
	})

	c := app.TestClient()

	for prefix, want := range map[string]string{
		"":     "http://test/app/user",
		"/api": "http://test/api/app/user",
	} {
		resp, err := c.Get("/app/user", c.WithHeader(http.HeaderXForwardedPrefix, prefix))
		qt.Assert(t, qt.IsNil(err))
		qt.Check(t, qt.Equals(string(resp.Body()), want), qt.Commentf("prefix %q", prefix))
		fasthttp.ReleaseResponse(resp)
	}
}
