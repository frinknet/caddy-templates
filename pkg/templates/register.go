package templates

import (
	_ "unsafe"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"

	// Caddy's file_server imports the upstream templates package, whose init
	// registers the "templates" directive and the http.handlers.templates
	// module. Both registries panic on a duplicate, and a package always
	// initializes before its importers, so importing it here guarantees it has
	// already run and its entries can be taken over. That keeps the standard
	// directive and module names instead of registering under different ones.
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/templates"
)

//go:linkname registeredDirectives github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile.registeredDirectives
var registeredDirectives map[string]httpcaddyfile.UnmarshalFunc

//go:linkname caddyModules github.com/caddyserver/caddy/v2.modules
var caddyModules map[string]caddy.ModuleInfo

func init() {
	requireTemplateRegistrations(registeredDirectives, caddyModules)

	delete(registeredDirectives, "templates")
	delete(caddyModules, "http.handlers.templates")

	httpcaddyfile.RegisterHandlerDirective("templates", parseArchetype)
	caddy.RegisterModule(Templates{})
}

func requireTemplateRegistrations(directives map[string]httpcaddyfile.UnmarshalFunc, modules map[string]caddy.ModuleInfo) {
	if directives == nil {
		panic("archetype: caddy's directive registry is unavailable; the caddy version is incompatible")
	}
	if modules == nil {
		panic("archetype: caddy's module registry is unavailable; the caddy version is incompatible")
	}
	if directives["templates"] == nil {
		panic("archetype: caddy's templates directive is unavailable; the caddy version is incompatible")
	}
	if info, ok := modules["http.handlers.templates"]; !ok || info.New == nil {
		panic("archetype: caddy's templates module is unavailable; the caddy version is incompatible")
	}
}
