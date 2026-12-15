package whatsapp

import (
	"time"

	"go.mau.fi/whatsmeow"
)

// socketLockGrace bounds how long a state read waits for whatsmeow's socket lock. Ordinary
// holders keep it for microseconds. One that keeps it longer is dialing, shaking hands or
// closing the socket, and none of those has a usable connection.
const socketLockGrace = 10 * time.Millisecond

// connectionCheck is one Client.IsConnected call made in the background. That call blocks for
// a whole redial, because whatsmeow holds its socket lock across the dial and the handshake.
type connectionCheck struct {
	client    *whatsmeow.Client
	done      chan struct{}
	connected bool // set before done closes
}

func startConnectionCheck(client *whatsmeow.Client) *connectionCheck {
	check := &connectionCheck{client: client, done: make(chan struct{})}
	asking := make(chan struct{})
	go func() {
		defer close(check.done)
		close(asking)
		check.connected = client.IsConnected()
	}()
	// Returning only once the goroutine runs keeps its scheduling delay out of the caller's
	// grace, so a process short of CPU does not report a healthy device as disconnected.
	<-asking
	return check
}

func (c *connectionCheck) finished() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *connectionCheck) answer() bool {
	grace := time.NewTimer(socketLockGrace)
	defer grace.Stop()
	select {
	case <-c.done:
	case <-grace.C:
	}
	// Both can be ready after a scheduling pause, and then the answer wins over the timer.
	return c.finished() && c.connected
}

// connectedNow reports whether client has a live socket without waiting for a redial to end.
// Readers share an unfinished check, so a dial that hangs holds one goroutine per device
// however often the state is read.
func (d *DeviceInstance) connectedNow(client *whatsmeow.Client) bool {
	d.checkMu.Lock()
	if d.check == nil || d.check.client != client || d.check.finished() {
		d.check = startConnectionCheck(client)
	}
	check := d.check
	d.checkMu.Unlock()
	return check.answer()
}
