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
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"go.uber.org/zap"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"github.com/go-sprout/sprout/sprigin"
	"github.com/yuin/goldmark"
	"go.uber.org/zap/exp/zapslog"
)

// customFuncsNamespace is the module namespace for template function plugins.
const customFuncsNamespace = "http.handlers.templates.functions"

// Templates is a middleware which executes response bodies as Go templates.
// The syntax is documented in the Go standard library's
// [text/template package](https://golang.org/pkg/text/template/).
// Note that ANY response body that matches and qualifies may be evaluated,
// even if it comes from a proxied backend.
//
// ⚠️ Template functions/actions can access the environment, files on disk,
// and make HTTP requests. This is extremely useful, but you need to make
// sure templates are only evaluated on content that you trust, control, or
// at least sanitize properly.
//
// ⚠️ Templates are still experimental, so they are subject to change.
//
// The Sprig function library is provided by [Sprout](https://github.com/go-sprout/sprout),
// a maintained fork of Sprig, through its compatibility layer. Every Sprig
// function is available, along with the functions Sprout adds, and the calls
// whose signature Sprout is changing log a warning naming the function.
//
// Custom template functions can be registered by creating a plugin module
// under the `http.handlers.templates.functions.*` namespace that implements
// the `CustomFunctions` interface. Every such module is loaded automatically,
// so no Archetype configuration is needed for it.
//
// Functions can also be defined as files in a directory, with the `templates`
// global option:
//
//	{
//	    templates {
//	        include /etc/archetype/funcs .html
//	    }
//	}
//
// Every file in the directory with the given extension becomes a function
// named after its path relative to the directory, without the extension and
// with path separators replaced by underscores. The file is rendered as a
// template with the arguments of the call, which makes it usable as a
// component:
//
//	{{ nav "/home" "/about" }}
//
// Subdirectories also become namespaces, so the same file is reachable through
// each directory above it. The function name is the first argument, and has to
// be quoted because a bare word in a template is itself a function call:
//
//	{{ admin "nav" "/home" }}     // funcs/admin/nav.html
//	{{ admin "users" "list" }}    // funcs/admin/users/list.html
//
// A file with the same name as a built-in or a sprig function overrides it,
// except while that file is being rendered, so a file can call the function it
// shadows. A directory and a file with the same name conflict; the file wins.
//
// A component file can return structured data instead of text by calling the
// `return` function. Its argument becomes the return value of the component,
// so a caller can assign it and access its fields:
//
//	// components/card.html
//	{{ return (dict "title" "Hello" "body" "World") }}
//
//	// page.html
//	{{ $card := card }}{{ $card.title }}: {{ $card.body }}
//
// Without a return call, the rendered text is returned as before. When
// multiple directories define the same file, each one can call the `return`
// function to return a value that wraps the one below it in the load order.
//
// In addition to the standard functions and the Sprig library, Caddy adds
// extra functions and data that are available to a template:
//
// ##### `.Args`
//
// A slice of arguments passed to this page/context, for example
// as the result of a [`include`](#include).
//
// ```
// {{index .Args 0}} // first argument
// ```
//
// ##### `.Cookie`
//
// Gets the value of a cookie by name.
//
// ```
// {{.Cookie "cookiename"}}
// ```
//
// ##### `env`
//
// Gets an environment variable.
//
// ```
// {{env "VAR_NAME"}}
// ```
//
// ##### `placeholder`
//
// Gets an [placeholder variable](/docs/conventions#placeholders).
// The braces (`{}`) have to be omitted.
//
// ```
// {{placeholder "http.request.uri.path"}}
// {{placeholder "http.error.status_code"}}
// ```
//
// As a shortcut, `ph` is an alias for `placeholder`.
//
// ```
// {{ph "http.request.method"}}
// ```
//
// ##### `.Host`
//
// Returns the hostname portion (no port) of the Host header of the HTTP request.
//
// ```
// {{.Host}}
// ```
//
// ##### `httpInclude`
//
// Includes the contents of another file, and renders it in-place,
// by making a virtual HTTP request (also known as a sub-request).
// The URI path must exist on the same virtual server because the
// request does not use sockets; instead, the request is crafted in
// memory and the handler is invoked directly for increased efficiency.
//
// ```
// {{httpInclude "/foo/bar?q=val"}}
// ```
//
// ##### `import`
//
// Reads and returns the contents of another file, and parses it
// as a template, adding any template definitions to the template
// stack. If there are no definitions, the filepath will be the
// definition name. Any `{{ define }}` blocks will be accessible by
// `{{ template }}` or `{{ block }}`. Imports must happen before the
// template or block action is called. Note that the contents are
// NOT escaped, so you should only import trusted template files.
//
// **filename.html**
// ```
// {{ define "main" }}
// content
// {{ end }}
// ```
//
// **index.html**
// ```
// {{ import "/path/to/filename.html" }}
// {{ template "main" }}
// ```
//
// ##### `include`
//
// Includes the contents of another file, rendering it in-place.
// Optionally can pass key-value pairs as arguments to be accessed
// by the included file. Use [`.Args N`](#args) to access the N-th
// argument, 0-indexed. Note that the contents are NOT escaped, so
// you should only include trusted template files.
//
// ```
// {{include "path/to/file.html"}}  // no arguments
// {{include "path/to/file.html" "arg0" 1 "value 2"}}  // with arguments
// ```
//
// ##### `readFile`
//
// Reads and returns the contents of another file, as-is.
// Note that the contents are NOT escaped, so you should
// only read trusted files.
//
// ```
// {{readFile "path/to/file.html"}}
// ```
//
// ##### `listFiles`
//
// Returns a list of the files in the given directory, which is relative
// to the template context's file root.
//
// ```
// {{listFiles "/mydir"}}
// ```
//
// ##### `fileExists`
//
// Returns true if the given file name, relative to the template context's file root,
// can be opened successfully.
//
// ```
// {{fileExists "path/to/file.html"}}
// ```
//
// ##### `fileStat`
//
// Returns [FileInfo](https://pkg.go.dev/io/fs#FileInfo) using [Stat](https://pkg.go.dev/io/fs#Stat)
// on the given file name, relative to the template context's file root.
//
// ```
// {{$css := fileStat "css/style.css" -}}
// <link rel="stylesheet" href="/css/style.css?v={{ $css.ModTime.Unix }}">
// ```
//
// ##### `markdown`
//
// Renders the given Markdown text as HTML and returns it. This uses the
// [Goldmark](https://github.com/yuin/goldmark) library,
// which is CommonMark compliant. It also has these extensions
// enabled: GitHub Flavored Markdown, Footnote, and syntax
// highlighting provided by [Chroma](https://github.com/alecthomas/chroma).
//
// ```
// {{markdown "My _markdown_ text"}}
// ```
//
// ##### `.RemoteIP`
//
// Returns the connection's IP address.
//
// ```
// {{.RemoteIP}}
// ```
//
// ##### `.ClientIP`
//
// Returns the real client's IP address, if `trusted_proxies` was configured,
// otherwise returns the connection's IP address.
//
// ```
// {{.ClientIP}}
// ```
//
// ##### `.Req`
//
// Accesses the current HTTP request, which has various fields, including:
//
//   - `.Method` - the method
//   - `.URL` - the URL, which in turn has component fields (Scheme, Host, Path, etc.)
//   - `.Header` - the header fields
//   - `.Host` - the Host or :authority header of the request
//
// ```
// {{.Req.Header.Get "User-Agent"}}
// ```
//
// ##### `.OriginalReq`
//
// Like [`.Req`](#req), except it accesses the original HTTP
// request before rewrites or other internal modifications.
//
// ##### `.RespHeader.Add`
//
// Adds a header field to the HTTP response.
//
// ```
// {{.RespHeader.Add "Field-Name" "val"}}
// ```
//
// ##### `.RespHeader.Del`
//
// Deletes a header field on the HTTP response.
//
// ```
// {{.RespHeader.Del "Field-Name"}}
// ```
//
// ##### `.RespHeader.Set`
//
// Sets a header field on the HTTP response, replacing any existing value.
//
// ```
// {{.RespHeader.Set "Field-Name" "val"}}
// ```
//
// ##### `httpError`
//
// Returns an error with the given status code to the HTTP handler chain.
//
// ```
// {{if not (fileExists $includedFile)}}{{httpError 404}}{{end}}
// ```
//
// ##### `redirect`
//
// Redirects the client to another URL instead of rendering a body. The first
// argument is the URL, which may be relative or absolute, and the optional
// second is the redirect status code. The code must be a 3xx; anything else,
// including an omitted code, becomes 302 Found, so a plain redirect is a
// temporary redirect that browsers do not cache.
//
// Like `httpError` it aborts the template, so nothing after it is rendered,
// and the response the underlying handler started is discarded in favour of
// the redirect.
//
// ```
// {{if not (.Cookie "session")}}{{redirect "/login" 303}}{{end}}
// {{redirect "https://example.com/moved" 301}}
// ```
//
// ##### `header`
//
// Sets a response header, overwriting any value already set. It is a
// shorthand for `{{ .RespHeader.Set name value }}`.
//
// ```
// {{header "Cache-Control" "no-store"}}
// ```
//
// ##### `respond`
//
// Writes a response with the given status code and optional headers, instead
// of rendering the template. Like `redirect` and `httpError` it aborts the
// template, so nothing after it is rendered and no body is written.
//
// The headers are optional and may be given as a dict, which is the usual
// way, or as alternating name and value arguments. They replace whatever the
// underlying handler set.
//
// ```
// {{respond 404}}
// {{respond 401 (dict "WWW-Authenticate" `Basic realm="restricted"`)}}
// {{respond 403 "X-Denied-By" "archetype"}}
// ```
//
// ##### `splitFrontMatter`
//
// Splits front matter out from the body. Front matter is metadata that
// appears at the very beginning of a file or string. Front matter can
// be in YAML, TOML, or JSON formats:
//
// **TOML** front matter starts and ends with `+++`:
//
// ```toml
// +++
// template = "blog"
// title = "Blog Homepage"
// sitename = "A Caddy site"
// +++
// ```
//
// **YAML** is surrounded by `---`:
//
// ```yaml
// ---
// template: blog
// title: Blog Homepage
// sitename: A Caddy site
// ---
// ```
//
// **JSON** is simply `{` and `}`:
//
// ```json
// {
// "template": "blog",
// "title": "Blog Homepage",
// "sitename": "A Caddy site"
// }
// ```
//
// The resulting front matter will be made available like so:
//
// - `.Meta` to access the metadata fields, for example: `{{$parsed.Meta.title}}`
// - `.Body` to access the body after the front matter, for example: `{{markdown $parsed.Body}}`
//
// ##### `stripHTML`
//
// Removes HTML from a string.
//
// ```
// {{stripHTML "Shows <b>only</b> text content"}}
// ```
//
// ##### `humanize`
//
// Transforms size and time inputs to a human readable format.
// This uses the [go-humanize](https://github.com/dustin/go-humanize) library.
//
// The first argument must be a format type, and the last argument
// is the input, or the input can be piped in. The supported format
// types are:
// - **size** which turns an integer amount of bytes into a string like `2.3 MB`
// - **time** which turns a time string into a relative time string like `2 weeks ago`
//
// For the `time` format, the layout for parsing the input can be configured
// by appending a colon `:` followed by the desired time layout. You can
// find the documentation on time layouts [in Go's docs](https://pkg.go.dev/time#pkg-constants).
// The default time layout is `RFC1123Z`, i.e. `Mon, 02 Jan 2006 15:04:05 -0700`.
//
// ```
// {{humanize "size" "2048000"}}
// {{placeholder "http.response.header.Content-Length" | humanize "size"}}
// {{humanize "time" "Fri, 05 May 2022 15:04:05 +0200"}}
// {{humanize "time:2006-Jan-02" "2022-May-05"}}
// ```
//
// ##### `pathEscape`
//
// Passes a string through `url.PathEscape`, replacing characters that have
// special meaning in URL path parameters (`?`, `&`, `%`).
//
// Useful e.g. to include filenames containing these characters in URL path
// parameters, or use them as an `img` element's `src` attribute.
//
// ```
// {{pathEscape "50%_valid_filename?.jpg"}}
// ```
//
// ##### `maybe`
//
// Invokes a custom template function only if it is registered (plugged-in)
// in the `http.handlers.templates.functions.*` namespace.
//
// The first argument is the function name, and any subsequent arguments
// are forwarded to that function. If the named function is not available,
// the invocation is ignored and a log message is emitted.
//
// This is useful for templates that optionally use components which may
// not be present in every build or environment.
//
// NOTE: This function is EXPERIMENTAL and subject to change or removal.
//
// ```
// {{ maybe "myOptionalFunc" "arg1" 2 }}
// ```
type Templates struct {
	// The root path from which to load files. Required if template functions
	// accessing the file system are used (such as include). Default is
	// `{http.vars.root}` if set, or current working directory otherwise.
	FileRoot string `json:"file_root,omitempty"`

	// The MIME types for which to render templates. It is important to use
	// this if the route matchers do not exclude images or other binary files.
	// Default is text/plain, text/markdown, and text/html.
	MIMETypes []string `json:"mime_types,omitempty"`

	// The template action delimiters. If set, must be precisely two elements:
	// the opening and closing delimiters. Default: `["{{", "}}"]`
	Delimiters []string `json:"delimiters,omitempty"`

	// Extensions adds functions to the template's func map. These often
	// act as components on web pages, for example. Every module in the
	// `http.handlers.templates.functions` namespace is loaded
	// automatically; listing them here is only needed to supply a module
	// configuration or to restrict which functions are loaded.
	ExtensionsRaw caddy.ModuleMap `json:"match,omitempty" caddy:"namespace=http.handlers.templates.functions"`

	// MarkdownExtensionsRaw configures markdown extensions, keyed by extension
	// name. Each extension is a module in the
	// `http.handlers.templates.markdown.extensions` namespace and implements
	// MarkdownExtension. List them under the `markdown { extension ... }`
	// subdirective to apply them; they stack on top of the built-ins.
	MarkdownExtensionsRaw caddy.ModuleMap `json:"markdown,omitempty" caddy:"namespace=http.handlers.templates.markdown.extensions"`

	// Attach lists values to attach to the template dot for every request this
	// handler serves, so a template reads one as {{ .Name }} without the caller
	// threading it through .Args. The value may contain placeholders, which are
	// resolved per request. When Attach is set, the template dot is a map that
	// carries the context's public surface ({{ .Args }}, {{ .Cookie }}, ...) plus
	// the attached names; with no Attach the dot is the context, as before.
	Attach []AttachEntry `json:"attach,omitempty"`

	// Render is a file from FileRoot to render as the whole response for every
	// request this handler serves. When set, the handler is terminal: it renders
	// the file and does not call the next handler, so a site needs neither
	// file_server nor a response body to render.
	Render string `json:"render,omitempty"`

	customFuncs []template.FuncMap
	funcs       *funcSet
	sprigFuncs  template.FuncMap
	markdown    goldmark.Markdown // built once at Provision
	fsmap       caddy.FileSystems // filesystem registry, set during Provision
	logger      *zap.Logger
}

// AttachEntry is one name and value attached to the template dot by the attach
// subdirective. The value may contain placeholders, resolved per request.
type AttachEntry struct {
	Name  string `json:"name,omitempty"`
	Value string `json:"value,omitempty"`
}

// CustomFunctions is the interface for registering custom template functions.
type CustomFunctions interface {
	// CustomTemplateFunctions should return the mapping from custom function names to implementations.
	CustomTemplateFunctions() template.FuncMap
}

// CaddyModule returns the Caddy module information.
func (Templates) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.templates",
		New: func() caddy.Module { return new(Templates) },
	}
}

// Provision provisions t.
func (t *Templates) Provision(ctx caddy.Context) error {
	t.logger = ctx.Logger()
	t.fsmap = ctx.FileSystems()

	// build the sprig functions with the server's logger, so that the warnings
	// about deprecated signatures show up in the log instead of on stderr
	t.sprigFuncs = sprigin.FuncMapWith(sprigin.WithLogger(slog.New(zapslog.NewHandler(ctx.Logger().Core()))))

	var err error

	t.markdown, err = buildMarkdown(ctx, t.MarkdownExtensionsRaw)
	if err != nil {
		return fmt.Errorf("building markdown processor: %v", err)
	}

	customFuncs, err := t.loadCustomFuncs(ctx)
	if err != nil {
		return err
	}
	t.customFuncs = customFuncs

	funcs, err := ctx.App(FuncsAppName)
	if err != nil {
		return fmt.Errorf("loading template functions: %v", err)
	}
	if app, ok := funcs.(*Funcs); ok && len(app.Dirs) > 0 {
		t.funcs, err = loadFuncFiles(app.Dirs, t.fsmap)
		if err != nil {
			return err
		}

		// a file overrides anything with the same name, so say so rather than
		// letting the override pass unnoticed
		for name := range t.funcs.files {
			if _, ok := builtinFuncNames[name]; ok {
				t.logger.Warn("template function file overrides a built-in function",
					zap.String("name", name))
				continue
			}
			if _, ok := defaultSprigFuncMap[name]; ok {
				t.logger.Warn("template function file overrides a sprig function",
					zap.String("name", name))
			}
		}
	}

	if t.MIMETypes == nil {
		t.MIMETypes = defaultMIMETypes
	}
	if t.FileRoot == "" {
		t.FileRoot = "{http.vars.root}"
	}
	return nil
}

// loadCustomFuncs returns the func maps of every module in the
// http.handlers.templates.functions namespace. Modules are loaded even when
// they are not listed in the Archetype so that plugins providing template
// functions work without any extra configuration; a module listed in the
// Archetype keeps its configuration, and any failure to provision it is
// reported. Modules which were not listed and cannot be provisioned as-is
// are skipped with a warning, since they may require configuration which
// has nothing to do with templates, such as an app that is not set up.
func (t *Templates) loadCustomFuncs(ctx caddy.Context) ([]template.FuncMap, error) {
	configs := make(caddy.ModuleMap, len(t.ExtensionsRaw))
	for name, raw := range t.ExtensionsRaw {
		configs[name] = raw
	}

	var customFuncs []template.FuncMap
	for _, modInfo := range caddy.GetModules(customFuncsNamespace) {
		name := strings.TrimPrefix(string(modInfo.ID), customFuncsNamespace+".")
		raw, configured := configs[name]
		delete(configs, name)

		val, err := ctx.LoadModuleByID(string(modInfo.ID), raw)
		if err != nil {
			if configured {
				return nil, fmt.Errorf("loading template extension %s: %v", name, err)
			}
			t.logger.Warn("template function module is unavailable; not loading it",
				zap.String("module", string(modInfo.ID)), zap.Error(err))
			continue
		}

		fnMod, ok := val.(CustomFunctions)
		if !ok {
			if configured {
				return nil, fmt.Errorf("module %s (%T) does not provide template functions", modInfo.ID, val)
			}
			t.logger.Warn("module in the template functions namespace does not provide template functions; not loading it",
				zap.String("module", string(modInfo.ID)), zap.Any("type", val))
			continue
		}

		customFuncs = append(customFuncs, fnMod.CustomTemplateFunctions())
	}

	// anything left over was configured but is not compiled into the binary
	if len(configs) > 0 {
		names := make([]string, 0, len(configs))
		for name := range configs {
			names = append(names, name)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("loading template extensions: no such module(s): %s", strings.Join(names, ", "))
	}

	return customFuncs, nil
}

// Validate ensures t has a valid configuration.
func (t *Templates) Validate() error {
	if len(t.Delimiters) != 0 && len(t.Delimiters) != 2 {
		return fmt.Errorf("delimiters must consist of exactly two elements: opening and closing")
	}
	return nil
}

func (t *Templates) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	// render is a terminal handler: it renders one file as the whole response
	// and does not call the next handler, so a site needs no file_server
	if t.Render != "" {
		return t.serveRender(w, r)
	}

	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufPool.Put(buf)

	// shouldBuf determines whether to execute templates on this response,
	// since generally we will not want to execute for images or CSS, etc.
	shouldBuf := func(status int, header http.Header) bool {
		ct := header.Get("Content-Type")
		for _, mt := range t.MIMETypes {
			if strings.Contains(ct, mt) {
				return true
			}
		}
		return false
	}

	rec := caddyhttp.NewResponseRecorder(w, buf, shouldBuf)

	err := next.ServeHTTP(rec, r)
	if err != nil {
		return err
	}
	if !rec.Buffered() {
		return nil
	}

	err = t.executeTemplate(rec, r)
	if err != nil {
		return err
	}

	// responses without a body (HEAD, 1xx, 204, 304) can't tell us the
	// length of the rendered template, so drop the header rather than
	// advertising the length of the empty buffer, and a 2xx response to
	// CONNECT must not have one at all (RFC 9110 §8.6)
	connectSuccess := r.Method == http.MethodConnect && rec.Status() >= 200 && rec.Status() <= 299
	if r.Method == http.MethodHead || connectSuccess || !bodyAllowedForStatus(rec.Status()) {
		rec.Header().Del("Content-Length")
	} else {
		rec.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	}
	rec.Header().Del("Accept-Ranges") // we don't know ranges for dynamically-created content
	rec.Header().Del("Last-Modified") // useless for dynamic content since it's always changing

	// we don't know a way to quickly generate etag for dynamic content,
	// and weak etags still cause browsers to rely on it even after a
	// refresh, so disable them until we find a better way to do this
	rec.Header().Del("Etag")

	return rec.WriteResponse()
}

// bodyAllowedForStatus reports whether a response with the given
// status may include a body, per RFC 9110 §6.4.1.
func bodyAllowedForStatus(status int) bool {
	switch {
	case status >= 100 && status <= 199:
		return false
	case status == http.StatusNoContent:
		return false
	case status == http.StatusNotModified:
		return false
	}
	return true
}

// fileSystem returns the fs.FS the handler reads from, with the configured
// root resolved against the request's replacer. The root may be prefixed with
// a filesystem name and a colon (e.g. "local:/srv/site") to select a named
// filesystem registered in the Caddy config; an unprefixed path uses the
// default (local OS) filesystem.
func (t *Templates) fileSystem(r *http.Request) fs.FS {
	if t.FileRoot == "" {
		return nil
	}
	repl, _ := r.Context().Value(caddy.ReplacerCtxKey).(*caddy.Replacer)
	root := t.FileRoot
	if repl != nil {
		root = repl.ReplaceAll(root, ".")
	}

	// split into filesystem name and path: "fsname:path" or just "path"
	fsName, fsPath := splitFSRoot(root)

	// look up the named filesystem; fall back to the default (local OS)
	var baseFS fs.FS
	if t.fsmap != nil {
		if fsName != "" {
			if v, ok := t.fsmap.Get(fsName); ok {
				baseFS = v
			}
		}
		if baseFS == nil {
			baseFS = t.fsmap.Default()
		}
	}
	if baseFS == nil {
		baseFS = osFS{}
	}

	// if there is a subdirectory path, root the filesystem there
	if fsPath != "" && fsPath != "." {
		// fs.Sub requires a valid fs.FS path (no leading slash).
		// For absolute OS paths, use os.DirFS directly.
		if filepath.IsAbs(fsPath) {
			return os.DirFS(fsPath)
		}
		if sub, err := fs.Sub(baseFS, cleanFSPath(fsPath)); err == nil {
			return sub
		}
		return nil
	}
	return baseFS
}

// osFS is an fs.FS backed by the local operating system's file system.
type osFS struct{}

func (osFS) Open(name string) (fs.File, error) { return os.Open(name) }

// splitFSRoot splits a root string into filesystem name and path. The format
// is "fsname:path"; if there is no colon, the whole string is the path and the
// filesystem name is empty (meaning the default/local OS filesystem).
func splitFSRoot(root string) (fsName, fsPath string) {
	if i := strings.Index(root, ":"); i >= 0 {
		return root[:i], root[i+1:]
	}
	return "", root
}

// serveRender renders the configured file as the whole response. It is the
// terminal path used when the render subdirective is set, so no next handler
// (such as file_server) is called and no request body needs to be produced.
func (t *Templates) serveRender(w http.ResponseWriter, r *http.Request) error {
	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufPool.Put(buf)

	ctx := &TemplateContext{
		Root:        t.fileSystem(r),
		Req:         r,
		RespHeader:  WrappedHeader{w.Header()},
		config:      t,
		CustomFuncs: t.customFuncs,
	}
	ctx.resolveAttach(r)

	// read the file into the buffer, then render it in place
	err := ctx.readFileToBuffer(t.Render, buf)
	if err != nil {
		w.Header().Del("Content-Length")
		w.Header().Del("Content-Type")
		return caddyhttp.Error(http.StatusInternalServerError, err)
	}

	err = ctx.executeTemplateInBuffer(t.Render, buf)
	if err != nil {
		// the rendered file is the response, so the headers describing a body
		// the underlying handler produced would be wrong to send
		w.Header().Del("Content-Length")
		w.Header().Del("Content-Type")
		w.Header().Del("Etag")
		w.Header().Del("Last-Modified")
		w.Header().Del("Accept-Ranges")
		w.Header().Del("Content-Encoding")
		w.Header().Del("Content-Range")

		if handlerErr, ok := errors.AsType[caddyhttp.HandlerError](err); ok {
			return handlerErr
		}
		return caddyhttp.Error(http.StatusInternalServerError, explainTemplateError(err))
	}

	// set the content type from the file extension, so a .html page renders as
	// text/html even though the request path does not end in .html; an unknown
	// extension (such as .tpl) defaults to text/html, since render serves pages
	ct := mime.TypeByExtension(path.Ext(t.Render))
	if ct == "" {
		ct = "text/html; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)

	// responses without a body (HEAD, 204, 304) can't advertise a length
	if r.Method == http.MethodHead || !bodyAllowedForStatus(http.StatusOK) {
		w.Header().Del("Content-Length")
	} else {
		w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	}
	w.Header().Del("Accept-Ranges")
	w.Header().Del("Last-Modified")
	w.Header().Del("Etag")

	w.WriteHeader(http.StatusOK)
	_, err = w.Write(buf.Bytes())
	return err
}

// executeTemplate executes the template contained in wb.buf and replaces it with the results.
func (t *Templates) executeTemplate(rr caddyhttp.ResponseRecorder, r *http.Request) error {
	ctx := &TemplateContext{
		Root:        t.fileSystem(r),
		Req:         r,
		RespHeader:  WrappedHeader{rr.Header()},
		config:      t,
		CustomFuncs: t.customFuncs,
	}
	ctx.resolveAttach(r)

	err := ctx.executeTemplateInBuffer(templateName(r), rr.Buffer())
	if err != nil {
		// Delete some headers that may have been set by the underlying
		// handler (such as file_server) which may break the error response.
		rr.Header().Del("Content-Length")
		rr.Header().Del("Content-Type")
		rr.Header().Del("Etag")
		rr.Header().Del("Last-Modified")
		rr.Header().Del("Accept-Ranges")
		rr.Header().Del("Content-Encoding")
		rr.Header().Del("Content-Range")

		// templates may return a custom HTTP error to be propagated to the client,
		// otherwise for any other error we assume the template is broken
		if handlerErr, ok := errors.AsType[caddyhttp.HandlerError](err); ok {
			return handlerErr
		}
		return caddyhttp.Error(http.StatusInternalServerError, explainTemplateError(err))
	}

	return nil
}

// templateName returns the name a rendered template is reported under. The
// request path is not always the file that was served, so a path that ends in a
// slash is resolved to the index file it stands for.
func templateName(r *http.Request) string {
	name := r.URL.Path
	if name == "" {
		name = "/"
	}
	if strings.HasSuffix(name, "/") {
		name += "index.html"
	}
	return name
}

var (
	// unknownFuncPattern matches the parse error for a template function that
	// is not registered.
	unknownFuncPattern = regexp.MustCompile(`function "([^"]+)" not defined`)

	// fieldPattern matches the execution error for a field that the template
	// context does not have.
	fieldPattern = regexp.MustCompile(`can't evaluate field (\w+) in type \*?templates\.TemplateContext`)
)

// explainTemplateError adds a hint to the errors that are most often caused by
// something other than a typo in the template.
func explainTemplateError(err error) error {
	message := err.Error()

	if match := unknownFuncPattern.FindStringSubmatch(message); match != nil {
		return fmt.Errorf("%w (if %s comes from a plugin, make sure that plugin is built into Archetype)", err, match[1])
	}

	if fieldPattern.MatchString(message) {
		return fmt.Errorf("%w (available on the template context: %s)", err, strings.Join(contextFields, ", "))
	}

	return err
}

// contextFields lists the fields and methods a template may use on the template
// context, so that a mistyped name can be corrected.
var contextFields = func() []string {
	typ := reflect.TypeOf(TemplateContext{})
	names := make([]string, 0, typ.NumField()+typ.NumMethod())
	for i := 0; i < typ.NumField(); i++ {
		if field := typ.Field(i); field.PkgPath == "" {
			names = append(names, "."+field.Name)
		}
	}
	for i := 0; i < typ.NumMethod(); i++ {
		names = append(names, "."+typ.Method(i).Name)
	}
	sort.Strings(names)
	return names
}()

// virtualResponseWriter is used in virtualized HTTP requests
// that templates may execute.
type virtualResponseWriter struct {
	status int
	header http.Header
	body   *bytes.Buffer
}

func (vrw *virtualResponseWriter) Header() http.Header {
	return vrw.header
}

func (vrw *virtualResponseWriter) WriteHeader(statusCode int) {
	vrw.status = statusCode
}

func (vrw *virtualResponseWriter) Write(data []byte) (int, error) {
	return vrw.body.Write(data)
}

var defaultMIMETypes = []string{
	"text/html",
	"text/plain",
	"text/markdown",
}

// Interface guards
var (
	_ caddy.Provisioner           = (*Templates)(nil)
	_ caddy.Validator             = (*Templates)(nil)
	_ caddyhttp.MiddlewareHandler = (*Templates)(nil)
)
