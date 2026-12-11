package templates

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/caddyserver/caddy/v2"
	"github.com/yuin/goldmark"
	highlighting "github.com/yuin/goldmark-highlighting/v2"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	gmhtml "github.com/yuin/goldmark/renderer/html"
)

const markdownExtensionsNamespace = "goldmark.extensions"

// MarkdownExtension extends the goldmark processor used by the markdown
// template function. Implement this interface and register a module in the
// http.handlers.templates.markdown.extensions namespace; list it under the
// `markdown { extension ... }` subdirective to apply it.
type MarkdownExtension interface {
	// Extend mutates md to add the extension's behavior. raw is the extension's
	// configuration as JSON, or nil if none was provided.
	Extend(md goldmark.Markdown, raw json.RawMessage) error
}

// defaultMarkdown builds the goldmark processor used by the markdown template
// function: GFM, footnotes, syntax highlighting via Chroma.
func defaultMarkdown() goldmark.Markdown {
	return goldmark.New(
		goldmark.WithExtensions(
			extension.GFM,
			extension.Footnote,
			highlighting.NewHighlighting(
				highlighting.WithFormatOptions(chromahtml.WithClasses(true)),
			),
		),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
		goldmark.WithRendererOptions(gmhtml.WithUnsafe()),
	)
}

// buildMarkdown builds the goldmark processor used by the markdown template
// function, starting from defaultMarkdown() and applying every extension
// module configured under the `markdown { extension ... }` subdirective.
func buildMarkdown(ctx caddy.Context, configs caddy.ModuleMap) (goldmark.Markdown, error) {
	md := defaultMarkdown()

	configs = cloneModuleMap(configs)

	var errs []error
	for _, modInfo := range caddy.GetModules(markdownExtensionsNamespace) {
		name := strings.TrimPrefix(string(modInfo.ID), markdownExtensionsNamespace+".")
		raw, configured := configs[name]
		delete(configs, name)

		val, err := ctx.LoadModuleByID(string(modInfo.ID), raw)
		if err != nil {
			if configured {
				errs = append(errs, fmt.Errorf("loading markdown extension %s: %v", name, err))
			}
			continue
		}

		ext, ok := val.(MarkdownExtension)
		if !ok {
			if configured {
				errs = append(errs, fmt.Errorf("module %s (%T) is not a markdown extension", modInfo.ID, val))
			}
			continue
		}

		if err := ext.Extend(md, raw); err != nil {
			errs = append(errs, fmt.Errorf("extending markdown with %s: %v", name, err))
			continue
		}
	}

	// anything left over was configured but is not compiled into the binary
	if len(configs) > 0 {
		names := make([]string, 0, len(configs))
		for name := range configs {
			names = append(names, name)
		}
		sort.Strings(names)
		errs = append(errs, fmt.Errorf("unknown markdown extensions: %s", strings.Join(names, ", ")))
	}

	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return md, nil
}

func cloneModuleMap(m caddy.ModuleMap) caddy.ModuleMap {
	if m == nil {
		return nil
	}
	out := make(caddy.ModuleMap, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
