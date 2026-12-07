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
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"

	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/dustin/go-humanize"
	"github.com/go-sprout/sprout/sprigin"
	"github.com/yuin/goldmark"
	highlighting "github.com/yuin/goldmark-highlighting/v2"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"go.uber.org/zap"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// TemplateContext is the TemplateContext with which HTTP templates are executed.
type TemplateContext struct {
	Root        fs.FS
	Req         *http.Request
	Args        []any // defined by arguments to funcInclude
	RespHeader  WrappedHeader
	CustomFuncs []template.FuncMap // functions added by plugins

	config *Templates
	tpl    *template.Template

	// attached holds the values resolved by resolveAttach for the current
	// request, keyed by name. buildDot merges them into the template dot so a
	// template reads one as {{ .Name }}.
	attached map[string]any

	// dot is the value the template is executed with. buildDot sets it to the
	// context itself when no attach is configured, or to a map carrying the
	// context's public surface plus the attached names when attach is used.
	dot any
	// dirSkip tracks which file to render for a name that is currently being
	// rendered, so that a file calling its own name resolves to the entry
	// below it in the load order instead of to itself. A nil map means every
	// name resolves to its last loaded entry, the one that shadows the rest.
	dirSkip map[string]int

	// ret holds a value set by the return function while a template function
	// file is being rendered. When it is set, funcFromFile returns it instead
	// of the rendered text, so a component can return structured data to its
	// caller. retSet distinguishes a return of nil from no return at all.
	ret    any
	retSet bool
}

// NewTemplate returns a new template intended to be evaluated with this
// context, as it is initialized with configuration from this context.
func (c *TemplateContext) NewTemplate(tplName string) *template.Template {
	c.tpl = template.New(tplName).Option("missingkey=zero")

	// customize delimiters, if applicable
	if c.config != nil && len(c.config.Delimiters) == 2 {
		c.tpl.Delims(c.config.Delimiters[0], c.config.Delimiters[1])
	}

	// add the sprig library
	c.tpl.Funcs(c.sprigFuncs())

	// add all custom functions
	for _, funcMap := range c.CustomFuncs {
		c.tpl.Funcs(funcMap)
	}

	// add our own library
	c.tpl.Funcs(c.builtinFuncs())

	// add the functions loaded from the configured directories last, so that a
	// file can override a built-in or a sprig function. The function being
	// rendered right now is left out, so that a file which shadows a built-in
	// can still call that built-in instead of calling itself forever.
	if c.config != nil && c.config.funcs != nil {
		c.tpl.Funcs(c.dirFuncs())
	}

	return c.tpl
}

// dirFuncs returns the functions loaded from the configured directories,
// including a dispatcher for each subdirectory so that the files inside can be
// called as "{{ dir name }}" as well as "{{ dir_name }}".
func (c *TemplateContext) dirFuncs() template.FuncMap {
	callable := make(map[string]func(args ...any) (any, error), len(c.config.funcs.files))
	for name, files := range c.config.funcs.files {
		if len(files) == 0 {
			continue
		}
		// a file calling its own name renders the entry below it, so that a
		// user template can call the global one, which can call the embedded
		// one; without a skip the last loaded entry is the one used
		idx := len(files) - 1
		if skip, ok := c.dirSkip[name]; ok && skip >= 0 && skip < idx {
			idx = skip
		} else if ok && skip < 0 {
			// the lowest entry called its own name: leave it out entirely, so
			// the name resolves to a built-in or sprig function, or errors
			continue
		}
		callable[name] = c.funcFromFile(name, idx, files[idx])
	}

	// a dispatcher is only added when no file already uses the namespace name
	for namespace := range c.config.funcs.namespaces {
		if _, taken := callable[namespace]; taken {
			continue
		}
		callable[namespace] = c.funcDispatch(namespace, callable)
	}

	funcs := make(template.FuncMap, len(callable))
	for name, fn := range callable {
		funcs[name] = fn
	}
	return funcs
}

// funcDispatch returns a function that calls the function named by its first
// argument inside the namespace, passing on the rest of the arguments. It is
// what makes "{{ admin nav }}" work for the file admin/nav.html.
func (c TemplateContext) funcDispatch(namespace string, callable map[string]func(args ...any) (any, error)) func(args ...any) (any, error) {
	return func(args ...any) (any, error) {
		if len(args) == 0 {
			return "", fmt.Errorf("%s: missing function name", namespace)
		}
		name, ok := args[0].(string)
		if !ok {
			return "", fmt.Errorf("%s: function name must be a string, got %T", namespace, args[0])
		}
		fn, ok := callable[namespace+"_"+name]
		if !ok {
			return "", fmt.Errorf("%s: no function named %q", namespace, name)
		}
		return fn(args[1:]...)
	}
}

// builtinFuncs returns the functions this module provides itself. They are
// registered after sprig and after the plugin functions, so that they take
// precedence over those. Functions loaded from a directory are registered after
// these, so that a file can override a built-in.
func (c *TemplateContext) builtinFuncs() template.FuncMap {
	return template.FuncMap{
		"include":          c.funcInclude,
		"readFile":         c.funcReadFile,
		"import":           c.funcImport,
		"httpInclude":      c.funcHTTPInclude,
		"stripHTML":        c.funcStripHTML,
		"markdown":         c.funcMarkdown,
		"splitFrontMatter": c.funcSplitFrontMatter,
		"listFiles":        c.funcListFiles,
		"fileStat":         c.funcFileStat,
		"env":              c.funcEnv,
		"placeholder":      c.funcPlaceholder,
		"ph":               c.funcPlaceholder, // shortcut
		"fileExists":       c.funcFileExists,
		"httpError":        c.funcHTTPError,
		"humanize":         c.funcHumanize,
		"maybe":            c.funcMaybe,
		"pathEscape":       url.PathEscape,
		"return":           c.funcReturn,
		"header":           c.funcHeader,
		"redirect":         c.funcRedirect,
		"respond":          c.funcRespond,
	}
}

// builtinFuncNames is the set of function names this module provides itself,
// derived from builtinFuncs so that it cannot drift from it.
var builtinFuncNames = func() map[string]struct{} {
	names := make(map[string]struct{})
	for name := range (&TemplateContext{}).builtinFuncs() {
		names[name] = struct{}{}
	}
	return names
}()

// OriginalReq returns the original, unmodified, un-rewritten request as
// it originally came in over the wire.
func (c TemplateContext) OriginalReq() http.Request {
	or, _ := c.Req.Context().Value(caddyhttp.OriginalRequestCtxKey).(http.Request)
	return or
}

// funcInclude returns the contents of filename relative to the site root and renders it in place.
// Note that included files are NOT escaped, so you should only include
// trusted files. If it is not trusted, be sure to use escaping functions
// in your template.
func (c TemplateContext) funcInclude(filename string, args ...any) (string, error) {
	bodyBuf := bufPool.Get().(*bytes.Buffer)
	bodyBuf.Reset()
	defer bufPool.Put(bodyBuf)

	err := c.readFileToBuffer(filename, bodyBuf)
	if err != nil {
		return "", err
	}

	c.Args = args

	err = c.executeTemplateInBuffer(filename, bodyBuf)
	if err != nil {
		return "", err
	}

	return bodyBuf.String(), nil
}

// funcFromFile returns a template function that renders the file with the
// arguments it was called with, which makes the file usable as a component.
// While the file is rendered, its own name resolves to the entry below it in
// the load order, so a file can call the file it shadows.
//
// If the file calls the return function, its argument is returned to the
// caller instead of the rendered text, so a component can return structured
// data (maps, slices, numbers, ...) rather than only text.
func (c TemplateContext) funcFromFile(name string, index int, filename string) func(args ...any) (any, error) {
	return func(args ...any) (any, error) {
		// mark that this file's entry is the one being rendered, so that a
		// call to its own name inside it resolves to the entry below it
		if c.dirSkip == nil {
			c.dirSkip = make(map[string]int)
		}
		c.dirSkip[name] = index - 1

		// a return from a previous render must not leak into this one
		c.ret = nil
		c.retSet = false

		bodyBuf := bufPool.Get().(*bytes.Buffer)
		bodyBuf.Reset()
		defer bufPool.Put(bodyBuf)

		// the file comes from the configured function directory, not from the
		// site root, so it is read straight from disk
		body, err := os.ReadFile(filename)
		if err != nil {
			return "", fmt.Errorf("%s: %v", filename, err)
		}
		bodyBuf.Write(body)

		c.Args = args

		err = c.executeTemplateInBuffer(filename, bodyBuf)
		if err != nil {
			return "", err
		}

		// the file called return, so the value it returned is the result
		if c.retSet {
			return c.ret, nil
		}

		return bodyBuf.String(), nil
	}
}

// funcReturn sets the value that the template function file currently being
// rendered returns to its caller, instead of the rendered text. It is how a
// component returns structured data:
//
//	{{ return (dict "title" "Hello" "items" (list 1 2 3)) }}
//
// The caller receives the value as-is and can assign it:
//
//	{{ $data := mycomponent }}
//	{{ $data.title }}
func (c *TemplateContext) funcReturn(value any) (string, error) {
	c.ret = value
	c.retSet = true
	return "", nil
}

// funcHeader sets a response header, overwriting any existing value. It is a
// shorthand for {{ .RespHeader.Set name value }}.
//
//	{{ header "Cache-Control" "no-store" }}
func (c TemplateContext) funcHeader(name, value string) string {
	c.RespHeader.Set(name, value)
	return ""
}

// funcReadFile returns the contents of a filename relative to the site root.
// Note that included files are NOT escaped, so you should only include
// trusted files. If it is not trusted, be sure to use escaping functions
// in your template.
func (c TemplateContext) funcReadFile(filename string) (string, error) {
	bodyBuf := bufPool.Get().(*bytes.Buffer)
	bodyBuf.Reset()
	defer bufPool.Put(bodyBuf)

	err := c.readFileToBuffer(filename, bodyBuf)
	if err != nil {
		return "", err
	}

	return bodyBuf.String(), nil
}

// readFileToBuffer reads a file into a buffer
func (c TemplateContext) readFileToBuffer(filename string, bodyBuf *bytes.Buffer) error {
	if c.Root == nil {
		return fmt.Errorf("root file system not specified")
	}

	file, err := c.Root.Open(cleanFSPath(filename))
	if err != nil {
		return err
	}
	defer file.Close()

	_, err = io.Copy(bodyBuf, file)
	if err != nil {
		return err
	}

	return nil
}

// funcHTTPInclude returns the body of a virtual (lightweight) request
// to the given URI on the same server. Note that included bodies
// are NOT escaped, so you should only include trusted resources.
// If it is not trusted, be sure to use escaping functions yourself.
func (c TemplateContext) funcHTTPInclude(uri string) (string, error) {
	// prevent virtual request loops by counting how many levels
	// deep we are; and if we get too deep, return an error
	recursionCount := 1
	if numStr := c.Req.Header.Get(recursionPreventionHeader); numStr != "" {
		num, err := strconv.Atoi(numStr)
		if err != nil {
			return "", fmt.Errorf("parsing %s: %v", recursionPreventionHeader, err)
		}
		if num >= 3 {
			return "", fmt.Errorf("virtual request cycle")
		}
		recursionCount = num + 1
	}

	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufPool.Put(buf)

	virtReq, err := http.NewRequest("GET", uri, nil)
	if err != nil {
		return "", err
	}
	virtReq.Host = c.Req.Host
	virtReq.RemoteAddr = "127.0.0.1:10000" // https://github.com/caddyserver/caddy/issues/5835
	virtReq.Header = c.Req.Header.Clone()
	virtReq.Header.Set("Accept-Encoding", "identity") // https://github.com/caddyserver/caddy/issues/4352
	virtReq.Trailer = c.Req.Trailer.Clone()
	virtReq.Header.Set(recursionPreventionHeader, strconv.Itoa(recursionCount))

	vrw := &virtualResponseWriter{body: buf, header: make(http.Header)}
	server := c.Req.Context().Value(caddyhttp.ServerCtxKey).(http.Handler)

	server.ServeHTTP(vrw, virtReq)
	if vrw.status >= 400 {
		// report the status the way it would appear on the wire, e.g.
		// "404 Not Found", since a bare number says little on its own
		status := strconv.Itoa(vrw.status)
		if text := http.StatusText(vrw.status); text != "" {
			status += " " + text
		}
		return "", errors.New(status)
	}

	err = c.executeTemplateInBuffer(uri, buf)
	if err != nil {
		return "", err
	}

	return buf.String(), nil
}

// funcImport parses the filename into the current template stack. The imported
// file will be rendered within the current template by calling {{ block }} or
// {{ template }} from the standard template library. If the imported file has
// no {{ define }} blocks, the name of the import will be the path
//
// If the filename contains glob metacharacters (*, ?, or [), it is expanded
// against the site root and every match is parsed into the template stack in
// sorted order, so a single import can pull in a whole tree of partials:
//
//	{{ import "/srv/app/*/inc" }}
func (c *TemplateContext) funcImport(filename string) (string, error) {
	if !strings.ContainsAny(filename, "*?[") {
		bodyBuf := bufPool.Get().(*bytes.Buffer)
		bodyBuf.Reset()
		defer bufPool.Put(bodyBuf)

		err := c.readFileToBuffer(filename, bodyBuf)
		if err != nil {
			return "", err
		}

		_, err = c.tpl.Parse(bodyBuf.String())
		if err != nil {
			return "", err
		}
		return "", nil
	}

	if c.Root == nil {
		return "", fmt.Errorf("root file system not specified")
	}

	matches, err := globFS(c.Root, path.Clean(filename))
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("import %s: no files matched", filename)
	}
	sort.Strings(matches)

	for _, match := range matches {
		bodyBuf := bufPool.Get().(*bytes.Buffer)
		bodyBuf.Reset()

		err := c.readFileToBuffer(match, bodyBuf)
		if err != nil {
			bufPool.Put(bodyBuf)
			return "", err
		}

		_, err = c.tpl.Parse(bodyBuf.String())
		bufPool.Put(bodyBuf)
		if err != nil {
			return "", err
		}
	}
	return "", nil
}

// cleanFSPath returns a path suitable for fs.FS operations: cleaned and
// relative, with no leading slash. fs.FS implementations reject paths that
// begin with "/".
func cleanFSPath(name string) string {
	return strings.TrimPrefix(path.Clean(name), "/")
}

// globFS expands a glob pattern against an fs.FS, returning the matching
// paths. It walks the pattern segment by segment, matching each segment with
// path.Match against the entries of the directory above it.
// A pattern with no metacharacter is returned unchanged, so a literal path that
// does not exist is reported as no match rather than opened.
func globFS(fsys fs.FS, pattern string) ([]string, error) {
	// split into segments, keeping the leading slash so results are absolute
	trimmed := strings.TrimPrefix(pattern, "/")
	segments := strings.Split(trimmed, "/")

	var matches []string
	var walk func(dir string, idx int) error
	walk = func(dir string, idx int) error {
		if idx >= len(segments) {
			matches = append(matches, dir)
			return nil
		}
		seg := segments[idx]
		last := idx == len(segments)-1

		// a segment with no metacharacter is a literal name to descend into
		if !strings.ContainsAny(seg, "*?[") {
			next := path.Join(dir, seg)
			if last {
				matches = append(matches, next)
				return nil
			}
			return walk(next, idx+1)
		}

		// read the directory and match each entry against the segment
		entries, err := fs.ReadDir(fsys, dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			ok, err := path.Match(seg, entry.Name())
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			next := path.Join(dir, entry.Name())
			if last {
				matches = append(matches, next)
				continue
			}
			if err := walk(next, idx+1); err != nil {
				return err
			}
		}
		return nil
	}

	if err := walk(".", 0); err != nil {
		return nil, err
	}
	return matches, nil
}

func (c *TemplateContext) executeTemplateInBuffer(tplName string, buf *bytes.Buffer) error {
	c.NewTemplate(tplName)

	_, err := c.tpl.Parse(buf.String())
	if err != nil {
		return err
	}

	buf.Reset() // reuse buffer for output

	return c.tpl.Execute(buf, c.buildDot())
}

// resolveAttach resolves the configured attach values for the current request
// and stores them on the context keyed by name. It is called once per request
// before the template is executed.
//
// A value that is a single bare placeholder, such as {re}, resolves to a map of
// every capture the replacer holds for that name: {name.0} is the full regexp
// match, {name.1}, {name.2}, ... are the capture groups. So attach Route {re}
// sets {{ .Route }} to the whole match set, and index .Route 0 is the full
// match (the same string as attach R0 {re.0}). Any other value is resolved as
// a string with placeholders replaced.
func (c *TemplateContext) resolveAttach(r *http.Request) {
	if c.config == nil || len(c.config.Attach) == 0 {
		return
	}
	repl, _ := r.Context().Value(caddy.ReplacerCtxKey).(*caddy.Replacer)
	c.attached = make(map[string]any, len(c.config.Attach))
	for _, a := range c.config.Attach {
		c.attached[a.Name] = resolveAttachValue(repl, a.Value)
	}
}

// barePlaceholderOnly matches a value that is exactly one bare {name}
// placeholder and nothing else, capturing the name.
var barePlaceholderOnly = regexp.MustCompile(`^\{([a-zA-Z0-9_]+)\}$`)

// resolveAttachValue resolves one attach value. A value that is a single bare
// placeholder with a {name.0} full match becomes a map of all its captures;
// anything else is a string with placeholders replaced.
func resolveAttachValue(repl *caddy.Replacer, value string) any {
	if repl == nil {
		return value
	}
	if m := barePlaceholderOnly.FindStringSubmatch(value); m != nil {
		name := m[1]
		// the Caddyfile adapter rewrites {re.N} to {http.regexp.N} but leaves a
		// bare {re} alone, so resolve the full match set under the real namespace
		ns := name
		if name == "re" {
			ns = "http.regexp"
		}
		if full := repl.ReplaceAll("{"+ns+".0}", ""); full != "" {
			captures := map[int]any{}
			for i := 0; ; i++ {
				s := repl.ReplaceAll("{"+ns+"."+strconv.Itoa(i)+"}", "")
				if s == "" {
					break
				}
				captures[i] = s
			}
			return captures
		}
	}
	return repl.ReplaceAll(value, "")
}

// buildDot returns the value the template is executed with. With no attach
// configured it is the context itself, so behavior is byte-identical to the
// stock handler. With attach configured it is a map carrying the context's
// public surface ({{ .Args }}, {{ .Cookie }}, {{ .Host }}, ...) plus the
// attached names, so {{ .Route }} resolves to an attached value.
func (c *TemplateContext) buildDot() any {
	if len(c.attached) == 0 {
		return c
	}
	dot := map[string]any{
		"Args":        c.Args,
		"Req":         c.Req,
		"RespHeader":  c.RespHeader,
		"Cookie":      c.Cookie,
		"Host":        c.Host,
		"ClientIP":    c.ClientIP,
		"RemoteIP":    c.RemoteIP,
		"OriginalReq": c.OriginalReq,
	}
	for name, value := range c.attached {
		dot[name] = value
	}
	return dot
}

func (c TemplateContext) funcPlaceholder(name string) (string, error) {
	repl := c.Req.Context().Value(caddy.ReplacerCtxKey).(*caddy.Replacer)

	// For safety, we don't want to allow the file placeholder in
	// templates because it could be used to read arbitrary files
	// if the template contents were not trusted.
	repl = repl.WithoutFile()

	value, _ := repl.Get(name)

	// propagate the request-body limit marker (a 413 from the request_body
	// max_size limit when {http.request.body} is truncated) so the template
	// aborts with that status rather than rendering a silently-truncated
	// body; the marker is wrapped in a status-carrying handler error so the
	// server renders the 413, and any other value, including unrelated
	// errors, is converted to a string as before
	if err, ok := value.(error); ok {
		if bodyLimit, ok := errors.AsType[caddyhttp.RequestBodyLimitError](err); ok {
			return "", caddyhttp.HandlerError{Err: bodyLimit, StatusCode: bodyLimit.StatusCode()}
		}
	}
	return caddy.ToString(value), nil
}

func (TemplateContext) funcEnv(varName string) string {
	return os.Getenv(varName)
}

// Cookie gets the value of a cookie with name.
func (c TemplateContext) Cookie(name string) string {
	cookies := c.Req.Cookies()
	for _, cookie := range cookies {
		if cookie.Name == name {
			return cookie.Value
		}
	}
	return ""
}

// RemoteIP gets the IP address of the connection's remote IP.
func (c TemplateContext) RemoteIP() string {
	ip, _, err := net.SplitHostPort(c.Req.RemoteAddr)
	if err != nil {
		return c.Req.RemoteAddr
	}
	return ip
}

// ClientIP gets the IP address of the real client making the request
// if the request is trusted (see trusted_proxies), otherwise returns
// the connection's remote IP.
func (c TemplateContext) ClientIP() string {
	address := caddyhttp.GetVar(c.Req.Context(), caddyhttp.ClientIPVarKey).(string)
	clientIP, _, err := net.SplitHostPort(address)
	if err != nil {
		clientIP = address // no port
	}
	return clientIP
}

// Host returns the hostname portion of the Host header
// from the HTTP request.
func (c TemplateContext) Host() (string, error) {
	host, _, err := net.SplitHostPort(c.Req.Host)
	if err != nil {
		if !strings.Contains(c.Req.Host, ":") {
			// common with sites served on the default port 80
			return c.Req.Host, nil
		}
		return "", err
	}
	return host, nil
}

// funcStripHTML returns s without HTML tags. Similar to PHP's strip_tags()
func (TemplateContext) funcStripHTML(s string) string {
	var buf bytes.Buffer
	depth := 0
	var quoteChar rune
	for _, ch := range s {
		switch {
		case depth > 0 && quoteChar == 0 && (ch == '"' || ch == '\''):
			// entering a quoted attribute value
			quoteChar = ch
		case depth > 0 && ch == quoteChar:
			// leaving a quoted attribute value
			quoteChar = 0
		case ch == '<' && quoteChar == 0:
			depth++
		case ch == '>' && quoteChar == 0:
			if depth > 0 {
				depth--
			} else {
				buf.WriteRune(ch) // stray '>' with no opening '<', keep it
			}
		default:
			if depth == 0 {
				buf.WriteRune(ch)
			}
		}
	}
	return buf.String()
}

// funcMarkdown renders the markdown body as HTML. The resulting
// HTML is NOT escaped so that it can be rendered as HTML.
func (TemplateContext) funcMarkdown(input any) (string, error) {
	inputStr := caddy.ToString(input)

	md := goldmark.New(
		goldmark.WithExtensions(
			extension.GFM,
			extension.Footnote,
			highlighting.NewHighlighting(
				highlighting.WithFormatOptions(
					chromahtml.WithClasses(true),
				),
			),
		),
		goldmark.WithParserOptions(
			parser.WithAutoHeadingID(),
		),
		goldmark.WithRendererOptions(
			gmhtml.WithUnsafe(), // TODO: this is not awesome, maybe should be configurable?
		),
	)

	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufPool.Put(buf)

	err := md.Convert([]byte(inputStr), buf)
	if err != nil {
		return "", err
	}

	return buf.String(), nil
}

// funcSplitFrontMatter parses front matter out from the beginning of input,
// and returns the separated key-value pairs and the body/content. input
// must be a "stringy" value.
func (TemplateContext) funcSplitFrontMatter(input any) (parsedMarkdownDoc, error) {
	meta, body, err := extractFrontMatter(caddy.ToString(input))
	if err != nil {
		return parsedMarkdownDoc{}, err
	}
	return parsedMarkdownDoc{Meta: meta, Body: body}, nil
}

// funcListFiles reads and returns a slice of names from the given
// directory relative to the root of c.
func (c TemplateContext) funcListFiles(name string) ([]string, error) {
	if c.Root == nil {
		return nil, fmt.Errorf("root file system not specified")
	}

	stat, err := fs.Stat(c.Root, cleanFSPath(name))
	if err != nil {
		return nil, err
	}
	if !stat.IsDir() {
		return nil, fmt.Errorf("%v is not a directory", name)
	}

	entries, err := fs.ReadDir(c.Root, cleanFSPath(name))
	if err != nil {
		return nil, err
	}

	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}

	return names, nil
}

// funcFileExists returns true if filename can be opened successfully.
func (c TemplateContext) funcFileExists(filename string) (bool, error) {
	if c.Root == nil {
		return false, fmt.Errorf("root file system not specified")
	}
	file, err := c.Root.Open(cleanFSPath(filename))
	if err == nil {
		file.Close()
		return true, nil
	}
	return false, nil
}

// funcFileStat returns Stat of a filename
func (c TemplateContext) funcFileStat(filename string) (fs.FileInfo, error) {
	if c.Root == nil {
		return nil, fmt.Errorf("root file system not specified")
	}

	file, err := c.Root.Open(cleanFSPath(filename))
	if err != nil {
		return nil, err
	}
	defer file.Close()

	return file.Stat()
}

// funcHTTPError returns a structured HTTP handler error. EXPERIMENTAL; SUBJECT TO CHANGE.
// Example usage: `{{if not (fileExists $includeFile)}}{{httpError 404}}{{end}}`
func (c TemplateContext) funcHTTPError(statusCode int) (bool, error) {
	// Delete some headers that may have been set by the underlying
	// handler (such as file_server) which may break the error response.
	c.RespHeader.Header.Del("Content-Length")
	c.RespHeader.Header.Del("Content-Type")
	c.RespHeader.Header.Del("Etag")
	c.RespHeader.Header.Del("Last-Modified")
	c.RespHeader.Header.Del("Accept-Ranges")
	c.RespHeader.Header.Del("Content-Encoding")
	c.RespHeader.Header.Del("Content-Range")

	return false, caddyhttp.Error(statusCode, nil)
}

// funcRedirect sends the client to another URL with a redirect status code,
// instead of rendering the response body. It works like httpError: it aborts
// the template and propagates a handler error, so no body is written.
//
// The status code must be a redirect (3xx). A code of 0, or one that is not a
// valid redirect, defaults to 302 Found. The default is 302 so that a plain
// `{{ redirect "/login" }}` behaves like a temporary redirect, which does not
// get cached by browsers the way a 301 does.
//
//	{{ redirect "/login" 303 }}
//	{{ redirect "https://example.com" }}          // 302
//	{{ redirect (printf "/docs/%s" .Slug) 301 }}
//
// Because the redirect is a handler error, anything after it in the template
// is not rendered.
func (c TemplateContext) funcRedirect(url string, statusCode int) (bool, error) {
	// only the redirect statuses make sense here; anything else, including 0
	// from a template that omits the argument, becomes a 302
	if statusCode < 300 || statusCode > 399 {
		statusCode = http.StatusFound
	}

	// the Location header is what makes the status a redirect, so drop any
	// stale one first
	c.RespHeader.Header.Del("Location")

	// like httpError, the headers of the response the underlying handler
	// produced would break the redirect, so they are removed
	c.RespHeader.Header.Del("Content-Length")
	c.RespHeader.Header.Del("Content-Type")
	c.RespHeader.Header.Del("Etag")
	c.RespHeader.Header.Del("Last-Modified")
	c.RespHeader.Header.Del("Accept-Ranges")
	c.RespHeader.Header.Del("Content-Encoding")
	c.RespHeader.Header.Del("Content-Range")

	c.RespHeader.Header.Set("Location", url)

	return false, caddyhttp.Error(statusCode, nil)
}

// funcRespond writes a response with the given status code and optional
// headers, instead of rendering the template. It works like httpError: it
// aborts the template and propagates a handler error, so nothing after it is
// rendered and no body is written.
//
// The headers are optional. They can be given as a dict, which is the usual
// way, or as alternating name and value arguments. Headers given this way
// replace whatever the underlying handler set.
//
//	{{ respond 404 }}
//	{{ respond 401 (dict "WWW-Authenticate" `Basic realm="restricted"`) }}
//	{{ respond 403 "X-Denied-By" "archetype" }}
//	{{ respond 503 (dict "Retry-After" "30") }}
//
// The headers that describe a body the underlying handler produced are
// removed first, since there is no body to describe.
func (c TemplateContext) funcRespond(statusCode int, headers ...any) (bool, error) {
	// the headers the underlying handler set describe a body that is not
	// going to be written, so they would be wrong to send
	c.RespHeader.Header.Del("Content-Length")
	c.RespHeader.Header.Del("Content-Type")
	c.RespHeader.Header.Del("Etag")
	c.RespHeader.Header.Del("Last-Modified")
	c.RespHeader.Header.Del("Accept-Ranges")
	c.RespHeader.Header.Del("Content-Encoding")
	c.RespHeader.Header.Del("Content-Range")

	if len(headers) == 1 {
		// a single argument is a dict, which is the usual way to write them
		switch h := headers[0].(type) {
		case map[string]any:
			// what a dict literal produces
			for name, value := range h {
				c.RespHeader.Header.Set(name, caddy.ToString(value))
			}
			return false, caddyhttp.Error(statusCode, nil)
		case map[string]string:
			for name, value := range h {
				c.RespHeader.Header.Set(name, value)
			}
			return false, caddyhttp.Error(statusCode, nil)
		case http.Header:
			for name, values := range h {
				for _, value := range values {
					c.RespHeader.Header.Set(name, value)
				}
			}
			return false, caddyhttp.Error(statusCode, nil)
		}
	}

	// otherwise the headers are alternating name and value arguments
	if len(headers)%2 != 0 {
		return false, fmt.Errorf("respond: headers must be a dict or alternating name and value arguments, got %d arguments", len(headers))
	}
	for i := 0; i < len(headers); i += 2 {
		name := caddy.ToString(headers[i])
		if name == "" {
			return false, fmt.Errorf("respond: header name must not be empty")
		}
		c.RespHeader.Header.Set(name, caddy.ToString(headers[i+1]))
	}

	return false, caddyhttp.Error(statusCode, nil)
}

// funcHumanize transforms size and time inputs to a human readable format.
//
// Size inputs are expected to be integers, and are formatted as a
// byte size, such as "83 MB".
//
// Time inputs are parsed using the given layout (default layout is RFC1123Z)
// and are formatted as a relative time, such as "2 weeks ago".
// See https://pkg.go.dev/time#pkg-constants for time layout docs.
func (c TemplateContext) funcHumanize(formatType, data string) (string, error) {
	// The format type can optionally be followed
	// by a colon to provide arguments for the format
	parts := strings.SplitN(formatType, ":", 2)

	switch parts[0] {
	case "size":
		dataint, dataerr := strconv.ParseUint(data, 10, 64)
		if dataerr != nil {
			return "", fmt.Errorf("humanize: size cannot be parsed: %s", dataerr.Error())
		}
		return humanize.Bytes(dataint), nil

	case "time":
		timelayout := time.RFC1123Z
		if len(parts) > 1 {
			timelayout = parts[1]
		}

		dataint, dataerr := time.Parse(timelayout, data)
		if dataerr != nil {
			return "", fmt.Errorf("humanize: time cannot be parsed: %s", dataerr.Error())
		}
		return humanize.Time(dataint), nil
	}

	return "", fmt.Errorf("no know function was given")
}

// funcMaybe invokes the plugged-in function named functionName if it is plugged in
// (is a module in the 'http.handlers.templates.functions' namespace). If it is not
// available, a log message is emitted.
//
// The first argument is the function name, and the rest of the arguments are
// passed on to the actual function.
//
// This function is useful for executing templates that use components that may be
// considered as optional in some cases (like during local development) where you do
// not want to require everyone to have a custom Caddy build to be able to execute
// your template.
//
// NOTE: This function is EXPERIMENTAL and subject to change or removal.
func (c TemplateContext) funcMaybe(functionName string, args ...any) (any, error) {
	for _, funcMap := range c.CustomFuncs {
		if fn, ok := funcMap[functionName]; ok {
			val := reflect.ValueOf(fn)
			if val.Kind() != reflect.Func {
				continue
			}
			argVals := make([]reflect.Value, len(args))
			for i, arg := range args {
				argVals[i] = reflect.ValueOf(arg)
			}
			returnVals := val.Call(argVals)
			switch len(returnVals) {
			case 0:
				return "", nil
			case 1:
				return returnVals[0].Interface(), nil
			case 2:
				var err error
				if !returnVals[1].IsNil() {
					err = returnVals[1].Interface().(error)
				}
				return returnVals[0].Interface(), err
			default:
				return nil, fmt.Errorf("maybe %s: invalid number of return values: %d", functionName, len(returnVals))
			}
		}
	}
	c.config.logger.Named("maybe").Warn("template function could not be found; ignoring invocation", zap.String("name", functionName))
	return "", nil
}

// WrappedHeader wraps niladic functions so that they
// can be used in templates. (Template functions must
// return a value.)
type WrappedHeader struct{ http.Header }

// Add adds a header field value, appending val to
// existing values for that field. It returns an
// empty string.
func (h WrappedHeader) Add(field, val string) string {
	h.Header.Add(field, val)
	return ""
}

// Set sets a header field value, overwriting any
// other values for that field. It returns an
// empty string.
func (h WrappedHeader) Set(field, val string) string {
	h.Header.Set(field, val)
	return ""
}

// Del deletes a header field. It returns an empty string.
func (h WrappedHeader) Del(field string) string {
	h.Header.Del(field)
	return ""
}

var bufPool = sync.Pool{
	New: func() any {
		return new(bytes.Buffer)
	},
}

// defaultSprigFuncMap is used when a template context has no configuration,
// which is the case in tests.
var defaultSprigFuncMap = sprigin.FuncMap()

// sprigFuncs returns the sprig functions to use for this context. When the
// templates handler has been provisioned it uses a map whose warnings go to
// the server log; otherwise it falls back to the default.
func (c *TemplateContext) sprigFuncs() template.FuncMap {
	if c.config != nil && c.config.sprigFuncs != nil {
		return c.config.sprigFuncs
	}
	return defaultSprigFuncMap
}

const recursionPreventionHeader = "Caddy-Templates-Include"
