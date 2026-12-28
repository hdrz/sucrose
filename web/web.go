// Package web holds the files the browser needs (templates, CSS, JS). They are
// embedded into the binary, so sucrose needs no files next to it at run time.
package web

import "embed"

// Templates holds web/templates/*.html.
//
// The "//go:embed" line below is a compiler directive, not a comment: it tells the
// Go compiler to copy the matching files into the binary and expose them as a
// read-only file system in this variable.
//
//go:embed templates/*.html
var Templates embed.FS

// Static holds web/static/*: the page script, styles and the uPlot library.
//
//go:embed static/*
var Static embed.FS
