# caddy-templates

An extended replacement for Caddy's built-in `templates` handler, packaged as a
drop-in Caddy v2 plugin.

Caddy ships a `templates` directive that renders `text/template` files on the
response path. This plugin modenizes many things.

### How it takes over

Caddy's `file_server` imports the upstream templates package, whose `init`
registers the `templates` directive and the `http.handlers.templates` module.
Both registries panic on a duplicate, so the plugin cannot register the same
names without first removing the upstream entries. `pkg/templates/register.go`
looks the upstream entries up, panics at startup if the expected Caddy version is
not present, deletes them, and registers its own. A Caddy upgrade that renames or
moves either registration therefore fails loudly at startup instead of silently
running the stock handler.

## What it adds

Everything the stock handler already does is kept:

- Modern Sprout functions extend the old Sprig lineup
- Template functions can now be defined as files in a directory, nestable through
  namespaces, so any HTML fragment becomes a callable function with no Go code
  (`templates { include <dir> [<ext>] }`). Not in the stock handler.
- Automatic loading of every template function plugin compiled into the build
  (modules in the `http.handlers.templates.functions.*` namespace). The stock
  handler only loads modules listed explicitly in the `extensions` block.
- `return`, so a component can return structured data instead of text.
- `header`, `redirect`, and `respond`, which act on the response and abort
  rendering (the stock handler only has `httpError`).
- `import` accepts a glob, so one import pulls in a whole tree of partials.
- `attach <name> <value>`, a `templates` subdirective that attaches a value to
  the template dot for every request, so a template reads `{{ .Name }}` without
  the caller threading it through `.Args`.
- `render <file>`, a `templates` subdirective that renders one file as the whole
  response, so a site needs neither `file_server` nor a body to render.
- Clearer errors that name the missing function or field and the file and line.

## Why this is more than a patch

Two of the changes above move the handler's center of gravity, and this is the
honest framing for anyone weighing a contribution upstream:

1. **Sprout replaces Masterminds/sprig.** Caddy still pins
   `Masterminds/sprig/v3`, which is archived. This handler uses
   [go-sprout/sprout](https://github.com/go-sprout/sprout), the maintained,
   API-compatible fork, through its `sprigin` compatibility layer. It is a
   dependency-era change: a few sprig calls whose signatures Sprout is
   deprecating log a warning naming the function rather than breaking. Small in
   diff, meaningful in maintenance posture.
2. **Templates can return values, not just text.** A template no longer has to
   render to bytes and stop. `return <value>` lets a component hand structured
   data back to its caller, and a file with no `return` still renders to text, so
   the two coexist and nothing existing breaks. This is the conceptual change: a
   template becomes a function with a return type, which is what makes real
   component composition possible without Go.

The file-based function directories are the feature that ties those two together:
components in the ordinary sense, built from plain HTML files.

## Backward compatibility

With no `templates { include ... }` config, behavior is byte-identical to the
stock handler. All new surface is opt-in. The only unavoidable change is the
sprig to sprout swap, which is API-compatible and warns rather than breaks on the
handful of shifting signatures.

## Upstreaming

The takeover wiring (deleting the upstream registrations and re-registering under
the same names) is a plugin-only trick and is not proposed for Caddy itself. The
clean path is to land the features above directly in
`modules/caddyhttp/templates`, split into independently reviewable commits, each
with unit tests:

1. sprig to sprout
2. `return` plus the response helpers
3. file-based function directories

## Configuration

Caddyfile, identical to the stock directive plus the global `include` option:

```caddyfile
{
	templates {
		include /srv/www/functions
		include /srv/www/site/parts .tmpl
	}
}

:80 {
	root * /srv/www
	templates
	file_server
}
```

```
templates [<matcher>] {
	mime <types...>
	between <open_delim> <close_delim>
	root <path>
	attach <name> <value...>
	render <file>
	extensions {
		<module> [<config>]
	}
	markdown {
		extension <module> [<config>]
	}
}
```

| Subdirective | Default | Effect |
| --- | --- | --- |
| `mime` | `text/html`, `text/plain`, `text/markdown` | response content types to render |
| `between` | `{{` `}}` | template delimiters, exactly two |
| `root` | `{http.vars.root}` | filesystem root for `include` and friends |<fsname>:path` may be used to select a named filesystem registered in the `filesystem` global option; an unprefixed path uses the local OS filesystem |
| `attach <name> <value...>` | none | attach a value (placeholders allowed) to the dot as `{{ .Name }}`; repeatable |
| `render <file>` | none | render one file from `root` as the whole response and stop; terminal, no `file_server` |
| `extensions` | none, all are loaded | configure a function module or limit which load |
| `markdown` | none | configure markdown extensions; GFM, footnotes, and syntax highlighting are always on |

`attach` and `render` are subdirectives of `templates` in a site block, not
global options:

```caddyfile
:8080 {
	templates {
		root /srv/app/base/tpl
		attach Route {http.request.uri.path}
		render /thing.tpl
	}
}
```

With `attach` set, the template dot is a map that carries the context's public
surface (`{{ .Args }}`, `{{ .Cookie }}`, `{{ .Host }}`, ...) plus the attached
names, so `{{ .Route }}` resolves to the attached value. With no `attach`, the
dot is the context, byte-identical to the stock handler.

A value that is a single bare placeholder, such as `{re}`, resolves to a map of
every capture the replacer holds for that name: index `0` is the full regexp
match, `1`, `2`, ... are the capture groups. So a `path_regexp` matcher named
`re` plus `attach Route {re}` gives `{{ index .Route 0 }}` (the whole match) and
`{{ index .Route 1 }}` (the first group):

```caddyfile
:8080 {
	@route path_regexp re /blog/([^/]+)/([^/]+)
	handle @route {
		templates {
			attach Route {re}
		}
		respond "{{ index .Route 0 }} {{ index .Route 1 }} {{ index .Route 2 }}"
	}
}
```

`/blog/hello/2026` → `/blog/hello/2026 hello 2026`.

`render` is terminal: the handler renders the file and does not call the next
handler, so the site needs no `file_server` and no request body.

`extensions` is only needed to pass configuration to a function module or to
restrict the set that loads. Every module in the
`http.handlers.templates.functions` namespace is loaded automatically; one that
fails to provision is logged and skipped unless it is listed here, in which case
the failure is fatal.

JSON:

```json
{
  "handler": "templates",
  "file_root": "/srv/www",
  "mime_types": ["text/html"],
  "delimiters": ["{{", "}}"],
  "attach": [{"name": "Route", "value": "{http.request.uri.path}"}],
  "render": "/thing.tpl",
  "match": {
    "diagram": {}
  }
}
```

## Function order

Functions are registered in this order, so a later one overrides an earlier one
of the same name:

1. sprig
2. function modules (`http.handlers.templates.functions.*`)
3. built-ins (see below)
4. files from the `include` directories

Files last means a file called `upper.html` shadows sprig's `upper`. A warning is
logged when a file overrides a built-in or a sprig function. When a file shadows
a function, calling that name inside the file reaches the layer it shadows
instead of recursing into itself.

## Function directories

`include <dir> [<ext>]` registers every file in `<dir>` with extension `<ext>`
(default `.html`) as a function. The name is the path relative to `<dir>` without
the extension, with path separators as underscores, because a dot is not valid in
a template function name. Hidden files and hidden directories are skipped.

| File | Callable as |
| --- | --- |
| `nav.html` | `{{ nav }}` |
| `admin/nav.html` | `{{ admin_nav }}` or `{{ admin "nav" }}` |
| `admin/users/list.html` | `{{ admin_users_list }}` or `{{ admin "users" "list" }}` |

Every directory along the path is a namespace, so `admin` dispatches to any
`admin_*` function. A file whose derived name is not a valid function name fails
provisioning rather than the first render. Multiple directories can repeat a name;
the load order is the order of the `include` lines and the last loaded file wins,
which gives a simple layering: a site's own `nav.html` overrides a shared one
without copying it.

## Components

A function file renders to text by default. `return` makes it return a value
instead, so a component can hand structured data to its caller:

```html
{{/* functions/card.html */}}
{{ $title := index .Args 0 }}
{{ return (dict "title" $title "href" (printf "/cards/%s" $title)) }}
```

```html
{{ $card := card "hello" }}
<a href="{{ $card.href }}">{{ $card.title }}</a>
```

## Built-in functions

All of Caddy's template functions are available. This plugin adds `return`,
`header`, `redirect`, and `respond`.

### Files and pages

| Function | Purpose |
| --- | --- |
| `include <file> [args...]` | render a file from `root` in place, arguments in `.Args` |
| `readFile <file>` | contents of a file from `root`, not rendered |
| `import <glob>` | parse a file's `{{ define }}` blocks into the current template; a path with `*`, `?`, or `[` expands against `root` and every match is parsed in sorted order |
| `httpInclude <uri>` | render another path on this server as if requested (max 3 levels) |
| `listFiles <dir>` | names in a directory under `root` |
| `fileExists <file>` | whether a file exists under `root` |
| `fileStat <file>` | `FileInfo` for a file under `root` |
| `markdown <text>` | render markdown to HTML (GFM, footnotes, syntax highlighting) |
| `splitFrontMatter <text>` | `{ "Meta": ..., "Body": ... }` or an error |
| `stripHTML <text>` | text with tags removed |
| `humanize "size" <bytes>` | formatted size, e.g. `83 MB` |
| `humanize "time[:<layout>]" <time>` | relative time, e.g. `2 weeks ago` |

### Response

These abort rendering and act on the response, so nothing after them runs.

| Function | Purpose |
| --- | --- |
| `return <value>` | return `<value>` from the component being rendered |
| `header <name> <value>` | set a response header |
| `redirect <url> [status]` | 3xx redirect, defaults to 302 |
| `respond <status> [headers...]` | write a status with optional headers |
| `httpError <status>` | status with no body |
| `placeholder <name>` / `ph <name>` | Caddy placeholder value, file placeholders disabled |
| `env <name>` | environment variable |
| `maybe <func> [args...]` | call a plugin function if it is present, else log and return empty |

### Request data

The template context exposes `.Req`, `.OriginalReq`, `.Host`, `.ClientIP`,
`.RemoteIP`, `.Cookie <name>`, and `.RespHeader`.

## Front matter

`splitFrontMatter` recognises three fences:

| Open | Close | Format |
| --- | --- | --- |
| `---` | `---` or `...` | YAML |
| `+++` | `+++` | TOML |
| `{` | `}` | JSON |

```html
{{ $doc := splitFrontMatter (readFile "posts/hello.md") }}
<h1>{{ $doc.Meta.title }}</h1>
{{ markdown $doc.Body }}
```

A document with no recognised fence returns its whole text as `Body` with a nil
`Meta`. An unterminated fence or a parse error is returned as a render error.

## Errors

A render error names the template file and line and explains a missing function
or field, instead of the bare `text/template` message. A handler error, such as a
413 from `request_body`, is passed through unchanged so the status still reaches
the client.

## Caveats

- Template output is not escaped. Only render content you control or trust.
- `httpInclude` makes an internal request; a route that matches its own output
  can loop until the three-level limit.
- `markdown` keeps raw HTML in its input; escape markup you do not want rendered.
- Plugins can extend the default goldmark processor by implementing `MarkdownExtension`
  and registering a module in the `goldmark.extensions` namespace,
  then enabling it under the `markdown { extension ... }` subdirective. Extenders run once
  when the processor is built and are cached for every request.
- Sprig's random and crypto helpers make output non-deterministic; avoid them in
  anything cached.

## Repository layout

```
templates.go          the single root Go file; blank-imports pkg/ so init() runs
pkg/templates/        the handler: parsing, context, functions, front matter
www/                  the default site and Caddyfile shipped in the image
test/                 unit and e2e harnesses
Dockerfile            the multi-stage scratch image build
build.sh              builds the image tag <name>:test
```

The Go root has exactly one file, `templates.go`, which blank-imports every
package so their `init()` registrations run in an `xcaddy` build. Everything else
lives under `pkg/`, with tests next to the package they test.

## Building

The image is built with `./build.sh`, which derives the tag from `NOTICE` (or the
directory name) and produces `<tag>:test`. The Dockerfile is multi-stage: assets,
a Caddy build via `xcaddy --replace` against the local tree, then a scratch
composition with the Caddy binary, `toybox`, certificates, timezone data,
licenses, and `www/`.

## Testing

Both layers run inside Docker; no host Go toolchain is used.

```sh
sh test/unit.sh    # gofmt -l . && go vet ./... && go test ./...
./build.sh         # build the image
sh test/e2e.sh     # run the image through the e2e harness
```

The unit layer needs no image. The e2e layer runs against the image `./build.sh`
produces and never builds it itself.
