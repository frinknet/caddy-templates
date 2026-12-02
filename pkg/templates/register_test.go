package templates

import (
	"testing"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
)

func assertPanics(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatalf("%s: expected a panic", name)
		}
	}()
	fn()
}

func testDirective(httpcaddyfile.Helper) ([]httpcaddyfile.ConfigValue, error) {
	return nil, nil
}

func testModuleInfo() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.templates",
		New: func() caddy.Module { return new(Templates) },
	}
}

func TestRequireTemplateRegistrationsRejectsMissingRegistries(t *testing.T) {
	modules := map[string]caddy.ModuleInfo{"http.handlers.templates": testModuleInfo()}
	directives := map[string]httpcaddyfile.UnmarshalFunc{"templates": testDirective}

	assertPanics(t, "missing directives", func() {
		requireTemplateRegistrations(nil, modules)
	})
	assertPanics(t, "missing modules", func() {
		requireTemplateRegistrations(directives, nil)
	})
}

func TestRequireTemplateRegistrationsRejectsMissingEntries(t *testing.T) {
	directives := map[string]httpcaddyfile.UnmarshalFunc{"templates": testDirective}

	assertPanics(t, "missing directive", func() {
		requireTemplateRegistrations(map[string]httpcaddyfile.UnmarshalFunc{}, map[string]caddy.ModuleInfo{})
	})
	assertPanics(t, "missing module", func() {
		requireTemplateRegistrations(directives, map[string]caddy.ModuleInfo{})
	})
	assertPanics(t, "module without constructor", func() {
		requireTemplateRegistrations(directives, map[string]caddy.ModuleInfo{
			"http.handlers.templates": {ID: "http.handlers.templates"},
		})
	})
}

func TestRequireTemplateRegistrationsAcceptsUpstreamEntries(t *testing.T) {
	requireTemplateRegistrations(
		map[string]httpcaddyfile.UnmarshalFunc{"templates": testDirective},
		map[string]caddy.ModuleInfo{"http.handlers.templates": testModuleInfo()},
	)
}

func TestTemplatesLinkageIsAvailable(t *testing.T) {
	if registeredDirectives == nil {
		t.Fatal("expected caddy's directive registry to be linked")
	}
	if caddyModules == nil {
		t.Fatal("expected caddy's module registry to be linked")
	}
	if registeredDirectives["templates"] == nil {
		t.Fatal("expected the templates directive to be registered")
	}
	info, ok := caddyModules["http.handlers.templates"]
	if !ok {
		t.Fatal("expected the templates module to be registered")
	}
	if info.New == nil {
		t.Fatal("expected the templates module to have a constructor")
	}
	if _, ok := info.New().(*Templates); !ok {
		t.Fatalf("expected the templates module to construct *Templates, got %T", info.New())
	}
}
