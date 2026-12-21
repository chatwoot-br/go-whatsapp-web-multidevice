package whatsapp

// ResetGlobalState undoes InitWaCLI, whose state lasts as long as the process.
func ResetGlobalState() {
	globalStateMu.Lock()
	defer globalStateMu.Unlock()
	cli, db, keysDB, deviceManager = nil, nil, nil, nil
}
