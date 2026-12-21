package whatsapp

// EnsureLogger sets the package logger, which only InitWaDB sets outside tests.
var EnsureLogger = ensureLogger

// ResetGlobalState undoes InitWaCLI, whose state lasts as long as the process.
func ResetGlobalState() {
	globalStateMu.Lock()
	defer globalStateMu.Unlock()
	cli, db, keysDB, deviceManager = nil, nil, nil, nil
}
