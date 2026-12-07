// version.go holds the plugin version reported in plugin.register.
//
// The release pipeline injects the real version at link time with
// -ldflags "-X main.version=<v>". Go only honours -X for a string var, so
// `version` must stay a var and must keep this exact name. VERSION remains the
// source of truth for local builds, and pluginVersion() is the single accessor
// every caller uses so the panel and plugin.register cannot disagree.
package main

// version is set at link time by the release pipeline.
var version = "1.0.14"

// pluginVersion returns the effective build version.
func pluginVersion() string {
	if version == "" {
		return "0.0.0"
	}
	return version
}
