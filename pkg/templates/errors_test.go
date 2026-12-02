package templates

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

func TestTemplateName(t *testing.T) {
	for _, tc := range []struct {
		path string
		want string
	}{
		{path: "/", want: "/index.html"},
		{path: "", want: "/index.html"},
		{path: "/index.html", want: "/index.html"},
		{path: "/blog/", want: "/blog/index.html"},
		{path: "/blog/post.html", want: "/blog/post.html"},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://example.com"+tc.path, nil)
		if got := templateName(req); got != tc.want {
			t.Errorf("templateName(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestExplainTemplateErrorUnknownFunction(t *testing.T) {
	err := fmt.Errorf(`template: /index.html:1: function "nosuchfunc" not defined`)

	got := explainTemplateError(err)
	if !strings.Contains(got.Error(), "nosuchfunc") {
		t.Errorf("expected the function name to be kept, got %q", got)
	}
	if !strings.Contains(got.Error(), "plugin") {
		t.Errorf("expected a hint about plugins, got %q", got)
	}
	// the original error must stay in the chain
	if !errors.Is(got, err) {
		t.Error("expected the original error to remain wrapped")
	}
}

func TestExplainTemplateErrorField(t *testing.T) {
	err := fmt.Errorf(`template: /index.html:1:8: executing "/index.html" at <.Nope>: can't evaluate field Nope in type *templates.TemplateContext`)

	got := explainTemplateError(err)
	for _, want := range []string{".Host", ".Cookie", ".Args"} {
		if !strings.Contains(got.Error(), want) {
			t.Errorf("expected %s to be listed as available, got %q", want, got)
		}
	}
}

func TestExplainTemplateErrorLeavesOtherErrorsAlone(t *testing.T) {
	err := errors.New("something else went wrong")
	if got := explainTemplateError(err); got != err {
		t.Errorf("expected the error to be returned unchanged, got %q", got)
	}
}

func TestExplainTemplateErrorKeepsHandlerErrors(t *testing.T) {
	handlerErr := caddyhttp.Error(http.StatusRequestEntityTooLarge, errors.New("too big"))
	if got := explainTemplateError(handlerErr); !errors.As(got, &handlerErr) {
		t.Errorf("expected the handler error to survive, got %T", got)
	}
}
