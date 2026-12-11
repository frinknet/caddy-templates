# Extending goldmark in caddy-templates

The `markdown` template function renders Markdown to HTML using [Goldmark](https://github.com/yuin/goldmark). The default processor includes:

- [GFM](https://github.com/yuin/goldmark#gfm) (GitHub Flavored Markdown)
- [Footnotes](https://github.com/yuin/goldmark/tree/master/extension#footnote)
- Syntax highlighting via [Chroma](https://github.com/alecthomas/chroma)

The processor is built once when the `templates` handler is provisioned and reused for every request — it is no longer rebuilt per call.

## Registering an extension

A plugin extends the default processor by implementing the `MarkdownExtension` interface and registering a module in the `goldmark.extensions` namespace. List it under the `markdown { extension ... }` subdirective to apply it:

```go
package myplugin

import (
	"encoding/json"

	"github.com/caddyserver/caddy/v2"
	"github.com/yuin/goldmark"
)

type taskListExtension struct{}

func (taskListExtension) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "goldmark.extensions.tasklist",
		New: func() caddy.Module { return new(taskListExtension) },
	}
}

func (taskListExtension) Provision(caddy.Context) error { return nil }

func (taskListExtension) Extend(md goldmark.Markdown, raw json.RawMessage) error {
	// add goldmark extensions here
	_ = md
	return nil
}
```

Then enable it in the Caddyfile:

```caddyfile
templates {
	markdown {
		extension tasklist {}
	}
}
```

## What an extender can do

Anything `goldmark.WithExtensions` supports:

```go
func (taskListExtension) Extend(md goldmark.Markdown, _ json.RawMessage) error {
	_ = extension.TaskList(md)
	_ = extension.Table(md)
	return nil
}
```

Or custom renderers, parsers, or AST transformers — anything that mutates a `*goldmark.Markdown` through Goldmark's extension points.

## Caveats

- Markdown extensions are configured per `templates` handler via the `markdown { extension ... }` subdirective, mirroring how `extensions { ... }` configures template function modules.
- Built-ins (GFM, footnotes, highlighting) are always present; extensions are additive.
- Extenders mutate a shared processor. Keep them side-effect free beyond the goldmark mutation itself.

## Compatibility with official Caddy templates

`caddy-templates` is a drop-in replacement for Caddy's stock `templates` handler — it takes over the `http.handlers.templates` module ID and the `templates` directive. `MarkdownExtension` lives in `github.com/frinknet/caddy-templates/pkg/templates`, which only exists when this plugin is in the build.

If you build with official Caddy templates instead:

1. **Do not import** `github.com/frinknet/caddy-templates/pkg/templates`. That package does not exist in stock Caddy and your plugin will not compile.
2. **Shadow the `markdown` function with a template file.** A file named `markdown` in your configured funcs directory overrides the built-in `markdown` function entirely:

```
templates {
    include /path/to/funcs .html
}
```

3. **Or gate the extension module behind a build tag** so your plugin compiles with either build:

```go
//go:build caddy_templates

package myplugin

import (
	"encoding/json"

	"github.com/caddyserver/caddy/v2"
	"github.com/yuin/goldmark"
)

type taskListExtension struct{}

func (taskListExtension) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "goldmark.extensions.tasklist",
		New: func() caddy.Module { return new(taskListExtension) },
	}
}

func (taskListExtension) Provision(caddy.Context) error { return nil }

func (taskListExtension) Extend(md goldmark.Markdown, raw json.RawMessage) error {
	// add goldmark extensions here
	_ = md
	return nil
}
```

Build caddy-templates sites with `-tags caddy_templates`; build official-Caddy sites without the tag. Stock Caddy simply never loads modules in the `goldmark.extensions.*` namespace, so they sit unused in the registry.

## Example plugin layout

```
myplugin/
├── myplugin.go       // Caddy module registration
└── markdown.go       // MarkdownExtension implementation
```

The module registers under `goldmark.extensions.*`, exactly like template function modules register under `http.handlers.templates.functions.*`. Stock Caddy never looks in that namespace, so extension modules compile and register harmlessly but are never discovered or applied.
