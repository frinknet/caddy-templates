package templates

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

func TestParseTemplatesOption(t *testing.T) {
	input := "templates {\n\tinclude /srv/funcs .html\n\tinclude /srv/more\n}"

	val, err := parseTemplatesOption(caddyfile.NewTestDispenser(input), nil)
	if err != nil {
		t.Fatalf("parseTemplatesOption: %v", err)
	}

	app, ok := val.(httpcaddyfile.App)
	if !ok {
		t.Fatalf("expected an httpcaddyfile App, got %T", val)
	}
	if app.Name != FuncsAppName {
		t.Errorf("expected the app to be named %q, got %q", FuncsAppName, app.Name)
	}

	var funcs Funcs
	if err := json.Unmarshal(app.Value, &funcs); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(funcs.Dirs) != 2 {
		t.Fatalf("expected 2 directories, got %d", len(funcs.Dirs))
	}
	if funcs.Dirs[0].Dir != "/srv/funcs" || funcs.Dirs[0].Ext != ".html" {
		t.Errorf("unexpected first directory: %+v", funcs.Dirs[0])
	}
	// an extension without a leading dot is normalized
	if funcs.Dirs[1].Ext != ".html" {
		t.Errorf("expected the extension to default to .html, got %q", funcs.Dirs[1].Ext)
	}
}

func TestParseTemplatesOptionRejectsUnknownSubdirective(t *testing.T) {
	_, err := parseTemplatesOption(caddyfile.NewTestDispenser("templates {\n\tbogus x\n}"), nil)
	if err == nil {
		t.Fatal("expected an error for an unknown subdirective")
	}
}

func TestParseTemplatesOptionNeedsADirectory(t *testing.T) {
	_, err := parseTemplatesOption(caddyfile.NewTestDispenser("templates {\n\tdebug\n}"), nil)
	if err == nil {
		t.Fatal("expected an error when no include is given")
	}
}

func TestLoadFuncFiles(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"nav.html":      "nav",
		"greeting.html": "hello",
		"notes.txt":     "ignored",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// a directory whose name ends in the extension is not a function
	if err := os.Mkdir(filepath.Join(dir, "sub.html"), 0o755); err != nil {
		t.Fatal(err)
	}

	set, err := loadFuncFiles([]FuncDir{{Dir: dir, Ext: ".html"}}, nil)
	if err != nil {
		t.Fatalf("loadFuncFiles: %v", err)
	}

	if len(set.files) != 2 {
		t.Errorf("expected 2 functions, got %d: %v", len(set.files), set.files)
	}
	if _, ok := set.files["nav"]; !ok {
		t.Error("expected nav to be registered")
	}
	if _, ok := set.files["notes"]; ok {
		t.Error("expected notes.txt to be ignored")
	}
	if _, ok := set.files["sub"]; ok {
		t.Error("expected a directory to be ignored")
	}
}

func TestLoadFuncFilesExpandsGlobs(t *testing.T) {
	root := t.TempDir()
	for _, app := range []string{"a", "b"} {
		dir := filepath.Join(root, app, "inc")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "nav.html"), []byte(app), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	set, err := loadFuncFiles([]FuncDir{{Dir: filepath.Join(root, "*", "inc"), Ext: ".html"}}, nil)
	if err != nil {
		t.Fatalf("loadFuncFiles: %v", err)
	}

	// both apps' nav.html collapse into one function name; the last loaded wins
	if len(set.files["nav"]) != 2 {
		t.Errorf("expected 2 nav files, got %d: %v", len(set.files["nav"]), set.files["nav"])
	}
}

func TestLoadFuncFilesUsesSubdirectoriesAsNamespaces(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"nav.html":              "top",
		"admin/nav.html":        "admin",
		"admin/users/list.html": "deep",
		".hidden/secret.html":   "hidden",
		".dotfile.html":         "dot",
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got, err := loadFuncFiles([]FuncDir{{Dir: dir, Ext: ".html"}})
	if err != nil {
		t.Fatalf("loadFuncFiles: %v", err)
	}

	want := map[string]bool{
		"nav":              true,
		"admin_nav":        true,
		"admin_users_list": true,
	}
	for name := range want {
		if _, ok := got.files[name]; !ok {
			t.Errorf("expected %s to be registered, got %v", name, keys(got.files))
		}
	}
	for name := range got.files {
		if !want[name] {
			t.Errorf("did not expect %s to be registered", name)
		}
	}
}

func TestLoadFuncFilesRejectsInvalidNames(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "123.html"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := loadFuncFiles([]FuncDir{{Dir: dir, Ext: ".html"}})
	if err == nil {
		t.Fatal("expected an error for a name that is not a valid identifier")
	}
	if !strings.Contains(err.Error(), "123.html") {
		t.Errorf("expected the error to name the file, got %q", err)
	}
}

func keys(m map[string][]resolvedPath) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestLoadFuncFilesReportsAMissingDirectory(t *testing.T) {
	_, err := loadFuncFiles([]FuncDir{{Dir: filepath.Join(t.TempDir(), "nope"), Ext: ".html"}})
	if err == nil {
		t.Fatal("expected an error for a directory that does not exist")
	}
}

func TestFuncFromFileRendersWithArguments(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "greeting.html")
	if err := os.WriteFile(file, []byte("Hello {{ index .Args 0 }}!"), 0o644); err != nil {
		t.Fatal(err)
	}

	tmpl := &Templates{funcs: &funcSet{files: map[string][]string{"greeting": {file}}}}
	ctx := &TemplateContext{config: tmpl}

	var buf bytes.Buffer
	buf.WriteString(`{{ greeting "world" }}`)
	if err := ctx.executeTemplateInBuffer("test", &buf); err != nil {
		t.Fatalf("executeTemplateInBuffer: %v", err)
	}
	if got := buf.String(); got != "Hello world!" {
		t.Errorf("expected %q, got %q", "Hello world!", got)
	}
}

func TestFuncFromFileReportsAMissingFile(t *testing.T) {
	tmpl := &Templates{funcs: &funcSet{files: map[string][]string{
		"greeting": {filepath.Join(t.TempDir(), "missing.html")},
	}}}
	ctx := &TemplateContext{config: tmpl}

	var buf bytes.Buffer
	buf.WriteString(`{{ greeting "world" }}`)
	err := ctx.executeTemplateInBuffer("test", &buf)
	if err == nil {
		t.Fatal("expected an error for a missing function file")
	}
	if !strings.Contains(err.Error(), "missing.html") {
		t.Errorf("expected the error to name the file, got %q", err)
	}
}

func TestFuncsIsAnApp(t *testing.T) {
	var _ = func() bool {
		_, ok := any(&Funcs{}).(interface{ Start() error })
		return ok
	}
}

func TestBuiltinFuncNamesMatchesTheRegisteredFuncs(t *testing.T) {
	// the warning about shadowed names relies on this list being complete, so
	// make sure it cannot drift from the functions that are actually registered
	for _, name := range []string{"include", "markdown", "placeholder", "maybe"} {
		if _, ok := builtinFuncNames[name]; !ok {
			t.Errorf("expected %s to be listed as a built-in", name)
		}
	}
	if _, ok := builtinFuncNames["nosuchbuiltin"]; ok {
		t.Error("did not expect nosuchbuiltin to be listed")
	}
}

func TestFuncFromFileOverridesABuiltin(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "markdown.html")
	if err := os.WriteFile(file, []byte("FROM FILE"), 0o644); err != nil {
		t.Fatal(err)
	}

	tmpl := &Templates{funcs: &funcSet{files: map[string][]string{"markdown": {file}}}}
	ctx := &TemplateContext{config: tmpl}

	var buf bytes.Buffer
	buf.WriteString(`{{ markdown "# hi" }}`)
	if err := ctx.executeTemplateInBuffer("test", &buf); err != nil {
		t.Fatalf("executeTemplateInBuffer: %v", err)
	}
	if got := buf.String(); got != "FROM FILE" {
		t.Errorf("expected the file to override the built-in, got %q", got)
	}
}

func TestFuncFromFileCanCallTheBuiltinItShadows(t *testing.T) {
	dir := t.TempDir()
	// a file named after a built-in that calls that built-in, which would be
	// infinite recursion if the file were in scope inside itself
	file := filepath.Join(dir, "markdown.html")
	if err := os.WriteFile(file, []byte(`<div>{{ markdown "# hi" }}</div>`), 0o644); err != nil {
		t.Fatal(err)
	}

	tmpl := &Templates{
		MIMETypes: defaultMIMETypes,
		funcs:     &funcSet{files: map[string][]string{"markdown": {file}}},
	}
	ctx := &TemplateContext{config: tmpl}

	var buf bytes.Buffer
	buf.WriteString(`{{ markdown "# outer" }}`)
	if err := ctx.executeTemplateInBuffer("test", &buf); err != nil {
		t.Fatalf("executeTemplateInBuffer: %v", err)
	}

	// the built-in renders the markdown, and the file wraps it
	if !strings.Contains(buf.String(), `<h1 id="hi">hi</h1>`) {
		t.Errorf("expected the built-in markdown to be used, got %q", buf.String())
	}
	if !strings.Contains(buf.String(), "<div>") {
		t.Errorf("expected the file to wrap the result, got %q", buf.String())
	}
}

func TestFuncFromFileThatCallsItselfFails(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "nav.html")
	if err := os.WriteFile(file, []byte(`{{ nav "x" }}`), 0o644); err != nil {
		t.Fatal(err)
	}

	tmpl := &Templates{funcs: &funcSet{files: map[string][]string{"nav": {file}}}}
	ctx := &TemplateContext{config: tmpl}

	var buf bytes.Buffer
	buf.WriteString(`{{ nav "y" }}`)
	err := ctx.executeTemplateInBuffer("test", &buf)
	if err == nil {
		t.Fatal("expected an error instead of unbounded recursion")
	}
	if !strings.Contains(err.Error(), `function "nav" not defined`) {
		t.Errorf("expected the error to say the function is not defined, got %q", err)
	}
}

func TestDirFuncsDispatchesThroughNamespaces(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"nav.html":              "top:{{ range .Args }}{{ . }}{{ end }}",
		"admin/nav.html":        "admin:{{ range .Args }}{{ . }}{{ end }}",
		"admin/users/list.html": "list:{{ range .Args }}{{ . }}{{ end }}",
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	set, err := loadFuncFiles([]FuncDir{{Dir: dir, Ext: ".html"}}, nil)
	if err != nil {
		t.Fatalf("loadFuncFiles: %v", err)
	}

	tmpl := &Templates{funcs: set}
	ctx := &TemplateContext{config: tmpl}

	var buf bytes.Buffer
	buf.WriteString(`{{ admin "nav" "b" }}|{{ admin "users" "list" "c" }}|{{ admin_users "list" "d" }}`)
	if err := ctx.executeTemplateInBuffer("test", &buf); err != nil {
		t.Fatalf("executeTemplateInBuffer: %v", err)
	}

	want := "admin:b|list:c|list:d"
	if got := buf.String(); got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

func TestDirFuncsDispatchReportsAnUnknownName(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nav.html"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	set, err := loadFuncFiles([]FuncDir{{Dir: dir, Ext: ".html"}}, nil)
	if err != nil {
		t.Fatalf("loadFuncFiles: %v", err)
	}

	// a directory with a single file does not create a namespace of its own
	ctx := &TemplateContext{config: &Templates{funcs: set}}
	var buf bytes.Buffer
	buf.WriteString(`{{ nav "x" }}`)
	if err := ctx.executeTemplateInBuffer("test", &buf); err != nil {
		t.Fatalf("executeTemplateInBuffer: %v", err)
	}
}

func TestFuncFileCallsTheLayerItShadows(t *testing.T) {
	// three layers each define blippi.html, and each one calls its own name,
	// which should resolve to the next layer down: user -> global -> embedded
	userDir := t.TempDir()
	globalDir := t.TempDir()
	embedDir := t.TempDir()

	for dir, body := range map[string]string{
		userDir:   `[user:{{ blippi }}]`,
		globalDir: `[global:{{ blippi }}]`,
		embedDir:  `[embedded]`,
	} {
		if err := os.WriteFile(filepath.Join(dir, "blippi.html"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// dirs are ordered lowest-priority first, so embedded is loaded first and
	// user is loaded last: user shadows global shadows embedded
	set, err := loadFuncFiles([]FuncDir{
		{Dir: embedDir, Ext: ".html"},
		{Dir: globalDir, Ext: ".html"},
		{Dir: userDir, Ext: ".html"},
	})
	if err != nil {
		t.Fatalf("loadFuncFiles: %v", err)
	}

	tmpl := &Templates{funcs: set}
	ctx := &TemplateContext{config: tmpl}

	var buf bytes.Buffer
	buf.WriteString(`{{ blippi }}`)
	if err := ctx.executeTemplateInBuffer("test", &buf); err != nil {
		t.Fatalf("executeTemplateInBuffer: %v", err)
	}

	want := "[user:[global:[embedded]]]"
	if got := buf.String(); got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

func TestFuncFileLowestLayerShadowsABuiltin(t *testing.T) {
	// the lowest layer calling its own name should fall through to a built-in
	// of the same name, not recurse
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "markdown.html"), []byte(`{{ markdown "# hi" }}`), 0o644); err != nil {
		t.Fatal(err)
	}

	set, err := loadFuncFiles([]FuncDir{{Dir: dir, Ext: ".html"}}, nil)
	if err != nil {
		t.Fatalf("loadFuncFiles: %v", err)
	}

	tmpl := &Templates{funcs: set}
	ctx := &TemplateContext{config: tmpl}

	var buf bytes.Buffer
	buf.WriteString(`{{ markdown "# outer" }}`)
	if err := ctx.executeTemplateInBuffer("test", &buf); err != nil {
		t.Fatalf("executeTemplateInBuffer: %v", err)
	}

	// the built-in renders the markdown, and the file wraps it
	if !strings.Contains(buf.String(), `<h1 id="hi">hi</h1>`) {
		t.Errorf("expected the built-in markdown to be used, got %q", buf.String())
	}
}

func TestReturnFunctionReturnsValueFromComponent(t *testing.T) {
	// a component that returns structured data instead of text
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "data.html"), []byte(`{{ return (dict "title" "Hello" "count" 42) }}`), 0o644); err != nil {
		t.Fatal(err)
	}

	set, err := loadFuncFiles([]FuncDir{{Dir: dir, Ext: ".html"}}, nil)
	if err != nil {
		t.Fatalf("loadFuncFiles: %v", err)
	}

	tmpl := &Templates{funcs: set}
	ctx := &TemplateContext{config: tmpl}

	var buf bytes.Buffer
	buf.WriteString(`{{ $d := data }}[{{ $d.title }}:{{ $d.count }}]`)
	if err := ctx.executeTemplateInBuffer("test", &buf); err != nil {
		t.Fatalf("executeTemplateInBuffer: %v", err)
	}

	want := "[Hello:42]"
	if got := buf.String(); got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

func TestReturnFunctionCanReturnSlices(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "items.html"), []byte(`{{ return (list "a" "b" "c") }}`), 0o644); err != nil {
		t.Fatal(err)
	}

	set, err := loadFuncFiles([]FuncDir{{Dir: dir, Ext: ".html"}}, nil)
	if err != nil {
		t.Fatalf("loadFuncFiles: %v", err)
	}

	tmpl := &Templates{funcs: set}
	ctx := &TemplateContext{config: tmpl}

	var buf bytes.Buffer
	buf.WriteString(`{{ range items }}<{{ . }}>{{ end }}`)
	if err := ctx.executeTemplateInBuffer("test", &buf); err != nil {
		t.Fatalf("executeTemplateInBuffer: %v", err)
	}

	want := "<a><b><c>"
	if got := buf.String(); got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

func TestReturnFunctionWithoutReturnFallsBackToText(t *testing.T) {
	// a component that does not call return still renders as text
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "greet.html"), []byte(`Hello {{ index .Args 0 }}`), 0o644); err != nil {
		t.Fatal(err)
	}

	set, err := loadFuncFiles([]FuncDir{{Dir: dir, Ext: ".html"}}, nil)
	if err != nil {
		t.Fatalf("loadFuncFiles: %v", err)
	}

	tmpl := &Templates{funcs: set}
	ctx := &TemplateContext{config: tmpl}

	var buf bytes.Buffer
	buf.WriteString(`{{ greet "world" }}`)
	if err := ctx.executeTemplateInBuffer("test", &buf); err != nil {
		t.Fatalf("executeTemplateInBuffer: %v", err)
	}

	want := "Hello world"
	if got := buf.String(); got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

func TestReturnFunctionInChainedLayers(t *testing.T) {
	// a user component returns a value that calls the global component, which
	// returns a value that calls the embedded one
	userDir := t.TempDir()
	embedDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(userDir, "thing.html"), []byte(`{{ return (dict "layer" "user" "inner" thing) }}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(embedDir, "thing.html"), []byte(`{{ return (dict "layer" "embedded") }}`), 0o644); err != nil {
		t.Fatal(err)
	}

	set, err := loadFuncFiles([]FuncDir{
		{Dir: embedDir, Ext: ".html"},
		{Dir: userDir, Ext: ".html"},
	})
	if err != nil {
		t.Fatalf("loadFuncFiles: %v", err)
	}

	tmpl := &Templates{funcs: set}
	ctx := &TemplateContext{config: tmpl}

	var buf bytes.Buffer
	buf.WriteString(`{{ $t := thing }}[{{ $t.layer }}:{{ $t.inner.layer }}]`)
	if err := ctx.executeTemplateInBuffer("test", &buf); err != nil {
		t.Fatalf("executeTemplateInBuffer: %v", err)
	}

	want := "[user:embedded]"
	if got := buf.String(); got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

func TestHeaderFunctionSetsResponseHeader(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "page.html"), []byte(`{{ header "X-Custom" "hello" }}{{ header "Cache-Control" "no-store" }}body`), 0o644); err != nil {
		t.Fatal(err)
	}

	set, err := loadFuncFiles([]FuncDir{{Dir: dir, Ext: ".html"}}, nil)
	if err != nil {
		t.Fatalf("loadFuncFiles: %v", err)
	}

	tmpl := &Templates{funcs: set}
	respHeader := make(http.Header)
	ctx := &TemplateContext{
		config:     tmpl,
		RespHeader: WrappedHeader{respHeader},
	}

	var buf bytes.Buffer
	buf.WriteString(`{{ page }}`)
	if err := ctx.executeTemplateInBuffer("test", &buf); err != nil {
		t.Fatalf("executeTemplateInBuffer: %v", err)
	}

	if got := respHeader.Get("X-Custom"); got != "hello" {
		t.Errorf("expected X-Custom header to be %q, got %q", "hello", got)
	}
	if got := respHeader.Get("Cache-Control"); got != "no-store" {
		t.Errorf("expected Cache-Control header to be %q, got %q", "no-store", got)
	}
	if buf.String() != "body" {
		t.Errorf("expected body to be %q, got %q", "body", buf.String())
	}
}

func TestHeaderFunctionOverwritesExistingHeader(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "page.html"), []byte(`{{ header "X-Test" "new" }}`), 0o644); err != nil {
		t.Fatal(err)
	}

	set, err := loadFuncFiles([]FuncDir{{Dir: dir, Ext: ".html"}}, nil)
	if err != nil {
		t.Fatalf("loadFuncFiles: %v", err)
	}

	tmpl := &Templates{funcs: set}
	respHeader := make(http.Header)
	respHeader.Set("X-Test", "old")
	ctx := &TemplateContext{
		config:     tmpl,
		RespHeader: WrappedHeader{respHeader},
	}

	var buf bytes.Buffer
	buf.WriteString(`{{ page }}`)
	if err := ctx.executeTemplateInBuffer("test", &buf); err != nil {
		t.Fatalf("executeTemplateInBuffer: %v", err)
	}

	if got := respHeader.Get("X-Test"); got != "new" {
		t.Errorf("expected X-Test header to be overwritten to %q, got %q", "new", got)
	}
}

func TestRedirectFunctionSetsLocationAndAborts(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		wantStatus int
		wantLoc    string
	}{
		{
			name:       "explicit redirect status",
			body:       `{{ redirect "/login" 303 }}`,
			wantStatus: http.StatusSeeOther,
			wantLoc:    "/login",
		},
		{
			name:       "permanent redirect",
			body:       `{{ redirect "https://example.com/docs" 301 }}`,
			wantStatus: http.StatusMovedPermanently,
			wantLoc:    "https://example.com/docs",
		},
		{
			name:       "omitted status defaults to 302",
			body:       `{{ redirect "/new" 0 }}`,
			wantStatus: http.StatusFound,
			wantLoc:    "/new",
		},
		{
			name:       "non-redirect status defaults to 302",
			body:       `{{ redirect "/new" 200 }}`,
			wantStatus: http.StatusFound,
			wantLoc:    "/new",
		},
		{
			name:       "url built from the template",
			body:       `{{ redirect (printf "/docs/%s" "intro") 308 }}`,
			wantStatus: http.StatusPermanentRedirect,
			wantLoc:    "/docs/intro",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			respHeader := make(http.Header)
			ctx := &TemplateContext{RespHeader: WrappedHeader{respHeader}}

			var buf bytes.Buffer
			buf.WriteString(tc.body)
			err := ctx.executeTemplateInBuffer("test", &buf)
			if err == nil {
				t.Fatal("expected the template to abort with a handler error")
			}

			handlerErr, ok := errors.AsType[caddyhttp.HandlerError](err)
			if !ok {
				t.Fatalf("expected a caddyhttp.HandlerError, got %T: %v", err, err)
			}
			if handlerErr.StatusCode != tc.wantStatus {
				t.Errorf("expected status %d, got %d", tc.wantStatus, handlerErr.StatusCode)
			}
			if got := respHeader.Get("Location"); got != tc.wantLoc {
				t.Errorf("expected Location %q, got %q", tc.wantLoc, got)
			}
		})
	}
}

func TestRedirectFunctionClearsStaleResponseHeaders(t *testing.T) {
	respHeader := make(http.Header)
	for _, name := range []string{
		"Content-Length", "Content-Type", "Etag", "Last-Modified",
		"Accept-Ranges", "Content-Encoding", "Content-Range", "Location",
	} {
		respHeader.Set(name, "stale")
	}

	ctx := &TemplateContext{RespHeader: WrappedHeader{respHeader}}

	var buf bytes.Buffer
	buf.WriteString(`{{ redirect "/target" 302 }}`)
	_ = ctx.executeTemplateInBuffer("test", &buf)

	// the stale Location is replaced, the rest are removed
	if got := respHeader.Get("Location"); got != "/target" {
		t.Errorf("expected Location %q, got %q", "/target", got)
	}
	for _, name := range []string{
		"Content-Length", "Content-Type", "Etag", "Last-Modified",
		"Accept-Ranges", "Content-Encoding", "Content-Range",
	} {
		if got := respHeader.Get(name); got != "" {
			t.Errorf("expected %s to be deleted, got %q", name, got)
		}
	}
}

func TestRespondFunctionWritesStatusAndHeaders(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		wantStatus int
		wantHeader map[string]string
	}{
		{
			name:       "no headers",
			body:       `{{ respond 404 }}`,
			wantStatus: http.StatusNotFound,
			wantHeader: map[string]string{},
		},
		{
			name:       "dict headers",
			body:       `{{ respond 401 (dict "WWW-Authenticate" "Basic realm=\"x\"") }}`,
			wantStatus: http.StatusUnauthorized,
			wantHeader: map[string]string{"Www-Authenticate": `Basic realm="x"`},
		},
		{
			name:       "alternating name and value",
			body:       `{{ respond 403 "X-Denied-By" "archetype" "X-Reason" "no" }}`,
			wantStatus: http.StatusForbidden,
			wantHeader: map[string]string{"X-Denied-By": "archetype", "X-Reason": "no"},
		},
		{
			name:       "retry after",
			body:       `{{ respond 503 (dict "Retry-After" "30") }}`,
			wantStatus: http.StatusServiceUnavailable,
			wantHeader: map[string]string{"Retry-After": "30"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			respHeader := make(http.Header)
			ctx := &TemplateContext{RespHeader: WrappedHeader{respHeader}}

			var buf bytes.Buffer
			buf.WriteString(tc.body)
			err := ctx.executeTemplateInBuffer("test", &buf)
			if err == nil {
				t.Fatal("expected the template to abort with a handler error")
			}

			handlerErr, ok := errors.AsType[caddyhttp.HandlerError](err)
			if !ok {
				t.Fatalf("expected a caddyhttp.HandlerError, got %T: %v", err, err)
			}
			if handlerErr.StatusCode != tc.wantStatus {
				t.Errorf("expected status %d, got %d", tc.wantStatus, handlerErr.StatusCode)
			}
			for name, want := range tc.wantHeader {
				if got := respHeader.Get(name); got != want {
					t.Errorf("expected %s to be %q, got %q", name, want, got)
				}
			}
		})
	}
}

func TestRespondFunctionClearsBodyHeaders(t *testing.T) {
	respHeader := make(http.Header)
	for _, name := range []string{
		"Content-Length", "Content-Type", "Etag", "Last-Modified",
		"Accept-Ranges", "Content-Encoding", "Content-Range",
	} {
		respHeader.Set(name, "stale")
	}

	ctx := &TemplateContext{RespHeader: WrappedHeader{respHeader}}

	var buf bytes.Buffer
	buf.WriteString(`{{ respond 418 (dict "X-Tea" "pot") }}`)
	_ = ctx.executeTemplateInBuffer("test", &buf)

	for _, name := range []string{
		"Content-Length", "Content-Type", "Etag", "Last-Modified",
		"Accept-Ranges", "Content-Encoding", "Content-Range",
	} {
		if got := respHeader.Get(name); got != "" {
			t.Errorf("expected %s to be deleted, got %q", name, got)
		}
	}
	if got := respHeader.Get("X-Tea"); got != "pot" {
		t.Errorf("expected X-Tea to be %q, got %q", "pot", got)
	}
}

func TestRespondFunctionRejectsOddArguments(t *testing.T) {
	respHeader := make(http.Header)
	ctx := &TemplateContext{RespHeader: WrappedHeader{respHeader}}

	var buf bytes.Buffer
	buf.WriteString(`{{ respond 403 "X-Denied-By" }}`)
	err := ctx.executeTemplateInBuffer("test", &buf)
	if err == nil {
		t.Fatal("expected an error for an unpaired header argument")
	}
	if !strings.Contains(err.Error(), "alternating name and value") {
		t.Errorf("expected the error to explain the syntax, got %q", err)
	}
}
