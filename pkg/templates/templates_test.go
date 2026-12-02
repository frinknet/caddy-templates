// Copyright 2015 Matthew Holt and The Caddy Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package templates

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"text/template"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

func TestServeHTTPErrorDeletesFileHeaders(t *testing.T) {
	for i, tc := range []struct {
		body       string
		wantStatus int
	}{
		{body: `{{httpError 404}}`, wantStatus: http.StatusNotFound},
		{body: `{{nosuchfunc}}`, wantStatus: http.StatusInternalServerError},
		{body: `{{include "missing.html"}}`, wantStatus: http.StatusInternalServerError},
	} {
		tmpl := &Templates{MIMETypes: defaultMIMETypes}
		next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Length", "123")
			w.Header().Set("Etag", `"abc"`)
			w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Range", "bytes 0-122/456")
			_, err := w.Write([]byte(tc.body))
			return err
		})

		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/index.html", nil)

		err := tmpl.ServeHTTP(w, r, next)
		handlerErr, ok := errors.AsType[caddyhttp.HandlerError](err)
		if !ok {
			t.Fatalf("Test %d: expected a handler error, got %v", i, err)
		}
		if handlerErr.StatusCode != tc.wantStatus {
			t.Errorf("Test %d: expected status %d, got %d", i, tc.wantStatus, handlerErr.StatusCode)
		}
		for _, name := range []string{"Content-Length", "Content-Type", "Etag", "Last-Modified", "Accept-Ranges", "Content-Encoding", "Content-Range"} {
			if got := w.Header().Get(name); got != "" {
				t.Errorf("Test %d: expected %s to be deleted, got %q", i, name, got)
			}
		}
	}
}

func TestServeHTTPContentLength(t *testing.T) {
	const (
		source   = `{{"hello"}} world`
		rendered = "hello world"
	)

	for _, tc := range []struct {
		name       string
		method     string
		status     int
		wantLength string // empty means the header must be absent
		wantBody   string
	}{
		{name: "GET reports rendered length", method: http.MethodGet, status: http.StatusOK, wantLength: strconv.Itoa(len(rendered)), wantBody: rendered},
		{name: "HEAD drops stale length", method: http.MethodHead, status: http.StatusOK},
		{name: "204 drops stale length", method: http.MethodGet, status: http.StatusNoContent},
		{name: "304 drops stale length", method: http.MethodGet, status: http.StatusNotModified},
		{name: "CONNECT 200 drops stale length", method: http.MethodConnect, status: http.StatusOK},
		{name: "CONNECT 407 reports rendered length", method: http.MethodConnect, status: http.StatusProxyAuthRequired, wantLength: strconv.Itoa(len(rendered)), wantBody: rendered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// next behaves like file_server: it advertises the length of the
			// unrendered template and writes a body only when one is allowed
			next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("Content-Length", strconv.Itoa(len(source)))
				w.WriteHeader(tc.status)
				if tc.wantBody != "" {
					_, err := w.Write([]byte(source))
					return err
				}
				return nil
			})

			tmpl := &Templates{MIMETypes: []string{"text/html"}}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, "/", nil)
			if err := tmpl.ServeHTTP(rec, req, next); err != nil {
				t.Fatalf("ServeHTTP: %v", err)
			}

			if rec.Code != tc.status {
				t.Errorf("expected status %d, got %d", tc.status, rec.Code)
			}
			gotLength, ok := rec.Header()["Content-Length"]
			switch {
			case tc.wantLength == "" && ok:
				t.Errorf("expected no Content-Length, got %q", gotLength)
			case tc.wantLength != "" && rec.Header().Get("Content-Length") != tc.wantLength:
				t.Errorf("expected Content-Length %q, got %q", tc.wantLength, rec.Header().Get("Content-Length"))
			}
			if body := rec.Body.String(); body != tc.wantBody {
				t.Errorf("expected body %q, got %q", tc.wantBody, body)
			}
		})
	}
}

func TestServeHTTPRedirectWritesARedirect(t *testing.T) {
	// the redirect has to survive the whole handler, not just the template:
	// the recorder buffers the body, so the status and Location must be what
	// the client sees, with no body
	tmpl := &Templates{MIMETypes: defaultMIMETypes}
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Length", "5")
		_, err := w.Write([]byte(`{{ redirect "/target" 301 }}`))
		return err
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)

	err := tmpl.ServeHTTP(rec, req, next)

	// a redirect is a handler error, which the server turns into the
	// response; do the same here, since no error chain is in place
	handlerErr, ok := errors.AsType[caddyhttp.HandlerError](err)
	if !ok {
		t.Fatalf("expected a handler error, got %v", err)
	}
	rec.Code = handlerErr.StatusCode

	if rec.Code != http.StatusMovedPermanently {
		t.Errorf("expected status %d, got %d", http.StatusMovedPermanently, rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/target" {
		t.Errorf("expected Location %q, got %q", "/target", got)
	}
	if body := rec.Body.String(); body != "" {
		t.Errorf("expected an empty body, got %q", body)
	}
}

func TestServeHTTPRespondWritesTheResponse(t *testing.T) {
	// the status and headers set by respond have to survive the whole
	// handler: the recorder buffers the body, so the handler error is what
	// carries them out
	tmpl := &Templates{MIMETypes: defaultMIMETypes}
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Content-Type", "text/html")
		_, err := w.Write([]byte(`{{ respond 429 (dict "Retry-After" "30") }}`))
		return err
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)

	err := tmpl.ServeHTTP(rec, req, next)

	handlerErr, ok := errors.AsType[caddyhttp.HandlerError](err)
	if !ok {
		t.Fatalf("expected a handler error, got %v", err)
	}
	rec.Code = handlerErr.StatusCode

	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("expected status %d, got %d", http.StatusTooManyRequests, rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "30" {
		t.Errorf("expected Retry-After %q, got %q", "30", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "" {
		t.Errorf("expected Content-Type to be cleared, got %q", got)
	}
	if body := rec.Body.String(); body != "" {
		t.Errorf("expected an empty body, got %q", body)
	}
}

func TestFansTemplatesParse(t *testing.T) {
	// every fans template must parse and only reference functions that exist,
	// so a typo in a function name fails here rather than at request time
	files, err := filepath.Glob("testdata/fans/*.tpl")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no fans templates found")
	}

	funcs := template.FuncMap{
		"placeholder": func(string) (string, error) { return "", nil },
		"respond":     func(int, ...any) (bool, error) { return false, nil },
		"header":      func(string, string) string { return "" },
		"redirect":    func(string, int) (bool, error) { return false, nil },
		"toJson":      func(any) string { return "" },
		"splitList":   func(string, string) []string { return nil },
		"dict":        func(...any) map[string]any { return nil },
	}

	for _, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if _, err := template.New(filepath.Base(file)).Funcs(funcs).Parse(string(body)); err != nil {
			t.Errorf("%s: %v", file, err)
		}
	}
}
