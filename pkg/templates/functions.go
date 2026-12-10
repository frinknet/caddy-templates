package templates

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
)

// FuncsAppName is the name of the app that carries the template function
// directories, so that the templates handler can pick them up from the context.
const FuncsAppName = "archetype_template_funcs"

// resolvedPath is a file reference through Caddy's filesystem map. fsName is
// empty for the default filesystem.
type resolvedPath struct {
	fsys  fs.FS
	path  string
	fsName string
}

// splitFSName splits name at the first colon into <fsname>:path. With no colon,
// the whole name is the path and the filesystem is the default.
func splitFSName(name string) (string, string) {
	if i := strings.IndexByte(name, ':'); i >= 0 {
		return name[:i], name[i+1:]
	}
	return "", name
}

// resolveFS resolves a <fsname>:path reference against the filesystem map.
// Unprefixed paths use the default filesystem. Prefixed paths select the
// registered filesystem by name.
func resolveFS(fsysMap caddy.FileSystems, name string) (fs.FS, string, error) {
	fsName, fsPath := splitFSName(name)

	var fsys fs.FS
	if fsName == "" {
		if fsysMap == nil {
			fsys = osFS{}
		} else {
			fsys = fsysMap.Default()
		}
	} else {
		if fsysMap == nil {
			return nil, "", fmt.Errorf("templates: unknown filesystem %q", fsName)
		}
		var ok bool
		fsys, ok = fsysMap.Get(fsName)
		if !ok {
			return nil, "", fmt.Errorf("templates: unknown filesystem %q", fsName)
		}
	}
	return fsys, fsPath, nil
}

func init() {
	caddy.RegisterModule(Funcs{})
	httpcaddyfile.RegisterGlobalOption("templates", parseTemplatesOption)
}

// FuncDir is a directory whose files are registered as template functions.
type FuncDir struct {
	// Dir is the directory to read. Relative paths are resolved against the
	// working directory of the server.
	Dir string `json:"dir"`

	// Ext is the file extension to pick up, including the leading dot.
	// Defaults to ".html".
	Ext string `json:"ext,omitempty"`
}

// Funcs is the app that holds the configured template function directories. It
// is populated by the `templates` global option and read by the templates
// handler when it provisions.
type Funcs struct {
	Dirs []FuncDir `json:"dirs,omitempty"`
}

// Provision provisions f.
func (f *Funcs) Provision(caddy.Context) error { return nil }

// Start starts the app. It has nothing to run.
func (f *Funcs) Start() error { return nil }

// Stop stops the app.
func (f *Funcs) Stop() error { return nil }

// Interface guards
var (
	_ caddy.App = (*Funcs)(nil)
)

// CaddyModule returns the Caddy module information.
func (Funcs) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  FuncsAppName,
		New: func() caddy.Module { return new(Funcs) },
	}
}

// parseTemplatesOption parses the `templates` global option. Syntax:
//
//	templates {
//	    include <dir> [<ext>]
//	}
//
// Every file in <dir> with the given extension becomes a template function
// named after its path relative to <dir>, without the extension, with path
// separators replaced by underscores: "nav.html" becomes "nav" and
// "admin/nav.html" becomes "admin_nav". Subdirectories are also registered as
// namespaces, so "admin/nav.html" can be called as "{{ admin "nav" }}" too; the
// name has to be quoted because a bare word in a template is a function call
// of its own. A dot is not used because it is not allowed in a template
// function name.
func parseTemplatesOption(d *caddyfile.Dispenser, _ any) (any, error) {
	d.Next() // consume option name

	funcs := new(Funcs)
	for d.NextBlock(0) {
		switch d.Val() {
		case "include":
			if !d.NextArg() {
				return nil, d.ArgErr()
			}
			dir := d.Val()

			ext := ".html"
			if d.NextArg() {
				ext = d.Val()
			}
			if d.NextArg() {
				return nil, d.ArgErr()
			}
			if !strings.HasPrefix(ext, ".") {
				ext = "." + ext
			}

			funcs.Dirs = append(funcs.Dirs, FuncDir{Dir: dir, Ext: ext})

		default:
			return nil, d.Errf("unrecognized templates option %s", d.Val())
		}
	}

	if len(funcs.Dirs) == 0 {
		return nil, d.Err("the templates option needs at least one include")
	}

	// hand the configuration to the app, which the handler reads from the
	// context when it provisions
	return httpcaddyfile.App{
		Name:  FuncsAppName,
		Value: caddyconfig.JSON(funcs, nil),
	}, nil
}

// loadFuncFiles maps a function name to the file that implements it. The name is
// the path of the file relative to its directory, without the extension, with
// the path separators replaced by underscores, so "nav.html" becomes "nav" and
// "admin/nav.html" becomes "admin_nav". Subdirectories therefore act as
// namespaces, since a dot is not allowed in a template function name.
// funcSet is the set of template functions loaded from the configured
// directories, together with the namespaces the subdirectories form.
type funcSet struct {
	// files maps a function name to the files that implement it, in load
	// order: the first entry was loaded first and the last entry last. The
	// last entry is the one a call resolves to; a file that calls its own
	// name resolves to the entry before it, and so on down the list, so a
	// user template shadows the global one which shadows the embedded one.
	files map[string][]resolvedPath

	// namespaces maps a namespace to the names inside it, so that
	// "admin/users/list.html" is reachable as "{{ admin users list }}".
	namespaces map[string][]string
}

func loadFuncFiles(dirs []FuncDir, fsysMap caddy.FileSystems) (*funcSet, error) {
	set := &funcSet{
		files:      make(map[string][]resolvedPath),
		namespaces: make(map[string][]string),
	}

	for _, dir := range dirs {
		ext := dir.Ext
		if ext == "" {
			ext = ".html"
		}

		fsys, fsDir, err := resolveFS(fsysMap, dir.Dir)
		if err != nil {
			return nil, fmt.Errorf("expanding template function directory %s: %v", dir.Dir, err)
		}

		fsName, _ := splitFSName(dir.Dir)

		err = fs.WalkDir(fsys, fsDir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if path != fsDir && strings.HasPrefix(entry.Name(), ".") {
					return fs.SkipDir
				}
				return nil
			}
			if strings.HasPrefix(entry.Name(), ".") {
				return nil
			}
			if !strings.HasSuffix(entry.Name(), ext) {
				return nil
			}

			rel, err := filepath.Rel(fsDir, path)
			if err != nil {
				return err
			}
			parts := strings.Split(strings.TrimSuffix(filepath.ToSlash(rel), ext), "/")
			name := strings.Join(parts, "_")

			if !validFuncName(name) {
				return fmt.Errorf("%s: %q is not a valid template function name", path, name)
			}

			set.files[name] = append(set.files[name], resolvedPath{fsys: fsys, path: path, fsName: fsName})

			for i := 1; i < len(parts); i++ {
				namespace := strings.Join(parts[:i], "_")
				set.namespaces[namespace] = append(set.namespaces[namespace], name)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("reading template function directory %s: %v", dir.Dir, err)
		}
	}

	return set, nil
}

// validFuncName reports whether name can be used as a template function name.
// It mirrors the rule the text/template package enforces, so that a bad file
// name is reported as a configuration error instead of panicking at render time.
func validFuncName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case r == '_':
		case unicode.IsLetter(r):
		case i > 0 && unicode.IsDigit(r):
		default:
			return false
		}
	}
	return true
}
