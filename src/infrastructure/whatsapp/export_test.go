package whatsapp

import (
	"testing"
	"time"
)

// EnsureLogger sets the package logger, which only InitWaDB sets outside tests.
var EnsureLogger = ensureLogger

// ResetGlobalState undoes InitWaCLI, whose state lasts as long as the process.
func ResetGlobalState() {
	globalStateMu.Lock()
	defer globalStateMu.Unlock()
	cli, deviceManager = nil, nil
}

// SetHistorySyncDebounceDelay sets how long the gateway waits after the phone's last history chunk before it merges
// the chats of hidden identifiers (LID) and sends history_sync_complete, until the test ends.
func SetHistorySyncDebounceDelay(t *testing.T, delay time.Duration) {
	historySyncDebounceMu.Lock()
	defer historySyncDebounceMu.Unlock()
	original := historySyncDebounceDelay
	historySyncDebounceDelay = delay
	t.Cleanup(func() {
		historySyncDebounceMu.Lock()
		defer historySyncDebounceMu.Unlock()
		historySyncDebounceDelay = original
	})
}
