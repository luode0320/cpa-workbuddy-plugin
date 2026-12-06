// panel.go embeds the management dashboard HTML.
//
// The page is a single self-contained document: no build step, no external
// assets, so the host can serve it straight from the plugin binary.
package main

import _ "embed"

//go:embed panel.html
var panelHTMLBytes []byte

// panelHTML returns the embedded dashboard document.
func panelHTML() []byte {
	return panelHTMLBytes
}
