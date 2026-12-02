// Package caddytemplates is the plugin entry point. It blank-imports every
// package under pkg/ so their init() functions register the plugin's modules
// with Caddy in an xcaddy build.
package caddytemplates

import (
	_ "github.com/frinknet/caddy-templates/pkg/templates"
)
