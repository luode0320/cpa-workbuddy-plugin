// instance_guard.go lets a superseded plugin instance retire its own
// long-running loops.
//
// The host hot-reload only records the old .so as retired; it never calls
// plugin_shutdown, so goroutines started by the previous instance keep running
// for the lifetime of the process. sync.Once does not help across instances -
// every .so carries its own copy of the package variables - so the only
// cross-instance signal is a marker file on disk.
//
// LobsterAI tolerates duplicated check-ins (the upstream claimedToday flag is
// authoritative) but every extra scheduler still issues redundant upstream
// calls and rewrites the shared state document, so the guard is applied to both
// resident loops.
package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	instanceGuardOnce sync.Once
	instanceGuardID   string
	// instanceMarkerOverride redirects the marker to a temp path for tests.
	instanceMarkerOverride string
)

// pluginInstancePath returns the ownership marker for this plugin. The name is
// plugin-scoped so two providers never overwrite each other's marker.
func pluginInstancePath() string {
	if instanceMarkerOverride != "" {
		return instanceMarkerOverride
	}
	return filepath.Join(os.TempDir(), "cpa-lobster-provider-instance")
}

// claimPluginInstance registers this instance once, taking over an orphaned
// marker left by a process that already exited.
func claimPluginInstance() {
	instanceGuardOnce.Do(func() {
		instanceGuardID = strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.Itoa(os.Getpid())
		if owner, err := os.ReadFile(pluginInstancePath()); err == nil {
			if orphanOwnerMarker(string(owner)) {
				logInfo("taking over orphan instance marker", map[string]any{
					"previous": strings.TrimSpace(string(owner)),
				})
			}
		}
		_ = os.WriteFile(pluginInstancePath(), []byte(instanceGuardID), 0o644)
	})
}

// orphanOwnerMarker reports whether the marker belongs to a process that no
// longer exists. The check is deliberately conservative: a marker we cannot
// parse is treated as a newer instance, because a false takeover would let two
// schedulers run side by side.
func orphanOwnerMarker(owner string) bool {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return true
	}
	idx := strings.LastIndex(owner, "-")
	if idx < 0 || idx == len(owner)-1 {
		return false
	}
	pid, err := strconv.Atoi(owner[idx+1:])
	if err != nil || pid <= 0 {
		return false
	}
	if pid == os.Getpid() {
		return false
	}
	return !processAlive(pid)
}

// pluginInstanceSuperseded reports whether a newer instance has taken over.
func pluginInstanceSuperseded() bool {
	claimPluginInstance()
	raw, err := os.ReadFile(pluginInstancePath())
	if err != nil {
		// Missing marker must never silence the loop.
		return false
	}
	owner := strings.TrimSpace(string(raw))
	if owner == instanceGuardID {
		return false
	}
	if orphanOwnerMarker(owner) {
		_ = os.WriteFile(pluginInstancePath(), []byte(instanceGuardID), 0o644)
		return false
	}
	return true
}

// retireIfSuperseded is the gate every resident loop calls once per iteration.
func retireIfSuperseded(loop string) bool {
	if !pluginInstanceSuperseded() {
		return false
	}
	logInfo("loop stopped: superseded by newer instance", map[string]any{"loop": loop})
	return true
}
