// SPDX-License-Identifier: AGPL-3.0-or-later

// Package web holds the page templates and static files embedded in the binary.
package web

import "embed"

// Assets is the templates and the static files. The names of the static files
// stand in the pattern, so that a test of the browser's part is not shipped.
//
//go:embed templates/*.html static/sudr.css static/sudr.mjs static/script.mjs
var Assets embed.FS
