package device

import "time"

// DeviceState represents the connection lifecycle of a WhatsApp device.
// States are intentionally string-based for easy logging and JSON responses.
type DeviceState string

const (
	DeviceStateDisconnected DeviceState = "disconnected"
	DeviceStateConnecting   DeviceState = "connecting"
	DeviceStateConnected    DeviceState = "connected"
	DeviceStateLoggedIn     DeviceState = "logged_in"
)

// Device describes a WhatsApp account/device tracked by the system.
type Device struct {
	ID          string      `json:"id"`
	PhoneNumber string      `json:"phone_number,omitempty"`
	DisplayName string      `json:"display_name,omitempty"`
	State       DeviceState `json:"state"`
	JID         string      `json:"jid,omitempty"`
	ProxyIP     string      `json:"proxy_ip,omitempty"`
	CreatedAt   time.Time   `json:"created_at"`
}

// LogoutResult separates the sessions WhatsApp revoked from those deleted from this server, since only the
// second can happen while WhatsApp is unreachable. Sessions are JIDs with the linked device's suffix.
// WhatsAppError says why a deleted session was not revoked, and is empty when all of them were.
type LogoutResult struct {
	DeviceID          string   `json:"device_id"`
	RevokedOnWhatsApp []string `json:"revoked_on_whatsapp"`
	DeletedLocally    []string `json:"deleted_locally"`
	WhatsAppError     string   `json:"whatsapp_error,omitempty"`
	Message           string   `json:"-"`
}
