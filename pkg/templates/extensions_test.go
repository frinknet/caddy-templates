package templates

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"text/template"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"github.com/yuin/goldmark"
	"go.uber.org/zap"
)

// testFuncsModule is a template function module which can be made to fail
// provisioning, so the different auto-discovery paths can be exercised.
type testFuncsModule struct {
	Required string `json:"required,omitempty"`
	Fail     bool   `json:"-"`
}

func (testFuncsModule) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.templates.functions.testfuncs",
		New: func() caddy.Module { return new(testFuncsModule) },
	}
}

func (m *testFuncsModule) Provision(caddy.Context) error {
	if m.Fail {
		return errors.New("cannot provision")
	}
	return nil
}

func (m *testFuncsModule) CustomTemplateFunctions() template.FuncMap {
	return template.FuncMap{"testfuncs": func() string { return "testfuncs" }}
}

// testNeedsConfigModule only provisions when it has been configured, which is
// what an auto-discovered module can never be.
type testNeedsConfigModule struct {
	Required string `json:"required,omitempty"`
}

func (testNeedsConfigModule) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.templates.functions.testneedsconfig",
		New: func() caddy.Module { return new(testNeedsConfigModule) },
	}
}

func (m *testNeedsConfigModule) Provision(caddy.Context) error {
	if m.Required == "" {
		return errors.New("required is required")
	}
	return nil
}

func (m *testNeedsConfigModule) CustomTemplateFunctions() template.FuncMap {
	return template.FuncMap{"testneedsconfig": func() string { return "testneedsconfig" }}
}

// testBrokenModule always fails to provision.
type testBrokenModule struct{}

func (testBrokenModule) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.templates.functions.testbroken",
		New: func() caddy.Module { return new(testBrokenModule) },
	}
}

func (*testBrokenModule) Provision(caddy.Context) error { return errors.New("cannot provision") }

func (*testBrokenModule) CustomTemplateFunctions() template.FuncMap {
	return template.FuncMap{"testbroken": func() string { return "testbroken" }}
}

// testNotFuncsModule lives in the functions namespace but provides no funcs.
type testNotFuncsModule struct{}

func (testNotFuncsModule) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.templates.functions.testnotfuncs",
		New: func() caddy.Module { return new(testNotFuncsModule) },
	}
}

func (testNotFuncsModule) Provision(caddy.Context) error { return nil }

var registerTestFuncsModules sync.Once

func registerFuncsModules() {
	registerTestFuncsModules.Do(func() {
		for _, mod := range []caddy.Module{
			testFuncsModule{},
			testNeedsConfigModule{},
			testBrokenModule{},
			testNotFuncsModule{},
		} {
			caddy.RegisterModule(mod)
		}
	})
}

func newTestContext(t *testing.T) caddy.Context {
	t.Helper()
	ctx, cancel := caddy.NewContext(caddy.Context{Context: context.Background()})
	t.Cleanup(cancel)
	return ctx
}

// provisionForTest runs the parts of Provision that do not need a full caddy
// config, so that the function loading can be tested on its own.
func provisionForTest(t *testing.T, tmpl *Templates) {
	t.Helper()
	if tmpl.logger == nil {
		tmpl.logger = zap.NewNop()
	}
	ctx := newTestContext(t)
	customFuncs, err := tmpl.loadCustomFuncs(ctx)
	if err != nil {
		t.Fatalf("loadCustomFuncs: %v", err)
	}
	tmpl.customFuncs = customFuncs
	if tmpl.MIMETypes == nil {
		tmpl.MIMETypes = defaultMIMETypes
	}
	if tmpl.FileRoot == "" {
		tmpl.FileRoot = "{http.vars.root}"
	}
}

func TestProvisionLoadsFunctionModulesWithoutConfiguration(t *testing.T) {
	registerFuncsModules()

	tmpl := &Templates{}
	provisionForTest(t, tmpl)

	if len(tmpl.customFuncs) == 0 {
		t.Fatal("expected auto-discovered template functions to be loaded")
	}

	var names []string
	for _, funcMap := range tmpl.customFuncs {
		for name := range funcMap {
			names = append(names, name)
		}
	}

	// the module that provisions cleanly is available without any config
	// configuration; the others are skipped rather than failing the server
	for _, want := range []string{"testfuncs"} {
		if !containsString(names, want) {
			t.Errorf("expected %s to be available, got %v", want, names)
		}
	}
	for _, unwanted := range []string{"testbroken", "testneedsconfig", "testnotfuncs"} {
		if containsString(names, unwanted) {
			t.Errorf("expected %s to be skipped, got %v", unwanted, names)
		}
	}
}

func TestProvisionConfiguredExtensionIsLoaded(t *testing.T) {
	registerFuncsModules()

	// an explicit configuration makes the module provisionable even though it
	// needs configuration which auto-discovery cannot supply
	tmpl := &Templates{
		ExtensionsRaw: caddy.ModuleMap{
			"testneedsconfig": []byte(`{"required":"yes"}`),
		},
	}
	provisionForTest(t, tmpl)

	var names []string
	for _, funcMap := range tmpl.customFuncs {
		for name := range funcMap {
			names = append(names, name)
		}
	}
	if !containsString(names, "testneedsconfig") {
		t.Errorf("expected testneedsconfig to be available, got %v", names)
	}
}

func TestProvisionConfiguredExtensionFailureIsFatal(t *testing.T) {
	registerFuncsModules()

	tmpl := &Templates{
		ExtensionsRaw: caddy.ModuleMap{
			"testbroken": []byte(`{}`),
		},
	}
	tmpl.logger = zap.NewNop()
	_, err := tmpl.loadCustomFuncs(newTestContext(t))
	if err == nil {
		t.Fatal("expected an error for a configured module that cannot provision")
	}
}

func TestProvisionUnknownExtensionIsError(t *testing.T) {
	registerFuncsModules()

	tmpl := &Templates{
		ExtensionsRaw: caddy.ModuleMap{
			"nosuchmodule": []byte(`{}`),
		},
	}
	tmpl.logger = zap.NewNop()
	_, err := tmpl.loadCustomFuncs(newTestContext(t))
	if err == nil {
		t.Fatal("expected an error for an extension which is not compiled in")
	}
}

// TestServeHTTPCustomFuncsAreRendered proves the auto-discovered funcs are
// actually wired into the template, not just collected.
func TestServeHTTPCustomFuncsAreRendered(t *testing.T) {
	registerFuncsModules()

	tmpl := &Templates{MIMETypes: defaultMIMETypes}
	provisionForTest(t, tmpl)

	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Content-Type", "text/html")
		_, err := w.Write([]byte(`{{testfuncs}}`))
		return err
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/index.html", nil)
	req = req.WithContext(context.WithValue(req.Context(), caddy.ReplacerCtxKey, caddy.NewReplacer()))
	if err := tmpl.ServeHTTP(rec, req, next); err != nil {
		t.Fatalf("ServeHTTP: %v", err)
	}
	if got := rec.Body.String(); got != "testfuncs" {
		t.Errorf("expected rendered template %q, got %q", "testfuncs", got)
	}
}

func containsString(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

// testMarkdownExtension is a markdown extension used by tests. It records that
// Extend was called and the config it received.
type testMarkdownExtension struct {
	Required string `json:"required,omitempty"`
}

func (testMarkdownExtension) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "goldmark.extensions.testmarkdown",
		New: func() caddy.Module { return new(testMarkdownExtension) },
	}
}

func (*testMarkdownExtension) Provision(caddy.Context) error { return nil }

var testMarkdownExtended bool
var testMarkdownRaw json.RawMessage

func (m *testMarkdownExtension) Extend(_ goldmark.Markdown, raw json.RawMessage) error {
	testMarkdownExtended = true
	testMarkdownRaw = raw
	return nil
}

// testBrokenMarkdownExtension always fails to provision.
type testBrokenMarkdownExtension struct{}

func (testBrokenMarkdownExtension) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "goldmark.extensions.testbrokenmarkdown",
		New: func() caddy.Module { return new(testBrokenMarkdownExtension) },
	}
}

func (*testBrokenMarkdownExtension) Provision(caddy.Context) error {
	return errors.New("cannot provision")
}

func (*testBrokenMarkdownExtension) Extend(goldmark.Markdown, json.RawMessage) error {
	return nil
}

var registerTestMarkdownExtensionsOnce sync.Once

func registerTestMarkdownExtensions() {
	registerTestMarkdownExtensionsOnce.Do(func() {
		for _, mod := range []caddy.Module{
			testMarkdownExtension{},
			testBrokenMarkdownExtension{},
		} {
			caddy.RegisterModule(mod)
		}
	})
}

func TestBuildMarkdownAppliesExtension(t *testing.T) {
	registerTestMarkdownExtensions()

	testMarkdownExtended = false
	testMarkdownRaw = nil

	md, err := buildMarkdown(newTestContext(t), caddy.ModuleMap{
		"testmarkdown": []byte(`{"required":"yes"}`),
	})
	if err != nil {
		t.Fatalf("buildMarkdown: %v", err)
	}
	if md == nil {
		t.Fatal("expected a markdown processor")
	}
	if !testMarkdownExtended {
		t.Errorf("expected testmarkdown extension to be applied")
	}
	if string(testMarkdownRaw) != `{"required":"yes"}` {
		t.Errorf("expected extension config %q, got %q", `{"required":"yes"}`, testMarkdownRaw)
	}

	// the built-in extensions are still present: a list renders as HTML
	out, err := renderMarkdown(md, "- a\n- b\n")
	if err != nil {
		t.Fatalf("markdown convert: %v", err)
	}
	if !strings.Contains(out, "<ul>") {
		t.Errorf("expected GFM list output, got %q", out)
	}
}

func TestBuildMarkdownUnknownExtensionErrors(t *testing.T) {
	registerTestMarkdownExtensions()

	_, err := buildMarkdown(newTestContext(t), caddy.ModuleMap{
		"nosuchmarkdownextension": []byte(`{}`),
	})
	if err == nil {
		t.Fatal("expected an error for an unknown markdown extension")
	}
}

func TestBuildMarkdownConfiguredExtensionFailureIsFatal(t *testing.T) {
	registerTestMarkdownExtensions()

	_, err := buildMarkdown(newTestContext(t), caddy.ModuleMap{
		"testbrokenmarkdown": []byte(`{}`),
	})
	if err == nil {
		t.Fatal("expected an error for a configured markdown extension that cannot provision")
	}
}

// renderMarkdown converts markdown with md and returns the rendered HTML.
func renderMarkdown(md goldmark.Markdown, input string) (string, error) {
	var buf bytes.Buffer
	if err := md.Convert([]byte(input), &buf); err != nil {
		return "", err
	}
	return buf.String(), nil
}
