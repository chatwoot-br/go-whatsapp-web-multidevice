package whatsapp

import (
	"errors"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waWa6"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// GetClient returns the current global client instance (alias for GetGlobalClient)
func GetClient() *whatsmeow.Client {
	globalStateMu.RLock()
	defer globalStateMu.RUnlock()
	return cli
}

// InitializeDeviceManager creates the global DeviceManager if it doesn't exist.
func InitializeDeviceManager(storeContainer, keysStoreContainer *sqlstore.Container, chatStorageRepo domainChatStorage.IChatStorageRepository) *DeviceManager {
	globalStateMu.Lock()
	defer globalStateMu.Unlock()
	if deviceManager == nil {
		deviceManager = NewDeviceManager(storeContainer, keysStoreContainer, chatStorageRepo)
	}
	return deviceManager
}

// GetDeviceManager returns the global DeviceManager.
func GetDeviceManager() *DeviceManager {
	globalStateMu.RLock()
	defer globalStateMu.RUnlock()
	return deviceManager
}

// newClient builds the client of any session. Its events have to reach handler(), which answers the
// reconnect requests that DisableLoginAutoReconnect takes away from whatsmeow.
func newClient(session *store.Device, logName string) *whatsmeow.Client {
	// Filtered logging avoids the EOF errors that every reconnection brings.
	client := whatsmeow.NewClient(session, newFilteredLogger(waLog.Stdout(logName, config.WhatsappLogLevel, true)))
	client.EnableAutoReconnect = true
	client.DisableLoginAutoReconnect = true
	client.AutoTrustIdentity = true
	// Asked for right before a login, when nil stops a dial that was answered after closeForGood. whatsmeow
	// reads this field without a lock, so it is set here, before any dial, and never replaced.
	client.GetClientPayload = func() *waWa6.ClientPayload {
		closing.Lock()
		defer closing.Unlock()
		if client.Store.Deleted {
			return nil
		}
		return client.Store.GetClientPayload()
	}
	return client
}

// Connect dials, unless another request has just connected the client: both then use that connection.
// A QR login that failed there would cancel its channel, and whatsmeow would close the connection that
// the other request's QR code belongs to.
func Connect(client *whatsmeow.Client) error {
	if err := client.Connect(); !errors.Is(err, whatsmeow.ErrAlreadyConnected) {
		return err
	}
	return nil
}

// ConnectAndKeepTrying dials once and returns the outcome. When the dial fails, whatsmeow's own
// retries go on in the background until the client connects or Disconnect is called.
//
// Use it to dial a paired client after Disconnect, which ends the retries that a drop had started:
// Connect alone would leave the device offline after an outage. Client.InitialAutoReconnect does
// not replace it, because it gives up on some failed handshakes and reports a failed dial as a success.
func ConnectAndKeepTrying(client *whatsmeow.Client) error {
	err := Connect(client)
	if err != nil {
		go client.DangerousInternals().AutoReconnect(client.BackgroundEventCtx)
	}
	return err
}
