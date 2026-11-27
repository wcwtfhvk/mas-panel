// Package web holds the embedded management UI and the default bootstrap template.
package web

import _ "embed"

//go:embed index.html
var IndexHTML string

//go:embed app.js
var AppJS string

//go:embed style.css
var StyleCSS string

//go:embed bootstrap.ps1
var BootstrapPS1 string
