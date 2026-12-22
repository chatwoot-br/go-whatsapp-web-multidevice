package usecase

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
)

// Intent: the logout answer names what WhatsApp revoked apart from what this server deleted, and claims
// a revocation only when WhatsApp confirmed it.
func TestLogoutNamesWhatWhatsAppRevoked(t *testing.T) {
	t.Run("WhatsApp confirms", func(t *testing.T) {
		link := newWhatsAppLink(t)
		var asked []string
		link.answer = func(request *waBinary.Node) (waBinary.Node, bool) {
			asked = append(asked, removedDevice(request))
			return confirmation(request), true
		}
		_, devices := newLoggedInDevice(t, link)
		broadcasts := receiveBroadcast(t)

		result, err := devices.LogoutDevice(context.Background(), testDeviceID)

		require.NoError(t, err)
		assert.Equal(t, []string{testDeviceID}, asked)
		assert.Equal(t, domainDevice.LogoutResult{
			DeviceID:          testDeviceID,
			RevokedOnWhatsApp: []string{testDeviceID},
			DeletedLocally:    []string{testDeviceID},
			Message:           "Logged out on WhatsApp and session deleted from this server.",
		}, result)
		assert.Equal(t, "DEVICE_REMOVED", receive(t, broadcasts, "the removal to be broadcast").Code)
	})

	t.Run("WhatsApp confirms and an older session is left", func(t *testing.T) {
		link := newWhatsAppLink(t)
		link.answer = func(request *waBinary.Node) (waBinary.Node, bool) { return confirmation(request), true }
		client, devices := newLoggedInDevice(t, link)
		older := *client.Store
		jid, err := types.ParseJID("6289605618749:3@s.whatsapp.net")
		require.NoError(t, err)
		older.ID = &jid
		require.NoError(t, older.Save(context.Background()))
		receiveBroadcast(t)

		result, err := devices.LogoutDevice(context.Background(), testDeviceID)

		require.NoError(t, err)
		assert.Equal(t, domainDevice.LogoutResult{
			DeviceID:          testDeviceID,
			RevokedOnWhatsApp: []string{testDeviceID},
			DeletedLocally:    []string{testDeviceID, "6289605618749:3@s.whatsapp.net"},
			WhatsAppError:     "an older session of this number has no connection to log it out with",
			Message: "Logged out on WhatsApp and session deleted from this server. An older session of the same number " +
				"was deleted here only. The phone may still list it: remove it there, under Linked devices.",
		}, result)
	})

	t.Run("WhatsApp never answers", func(t *testing.T) {
		link := newWhatsAppLink(t)
		// The gateway gives a request 45 seconds. Ending it when WhatsApp has the logout is the same
		// from there on, without the wait.
		request, expire := context.WithCancel(context.Background())
		link.answer = func(*waBinary.Node) (waBinary.Node, bool) {
			expire()
			return waBinary.Node{}, false
		}
		_, devices := newLoggedInDevice(t, link)
		receiveBroadcast(t)

		result, err := devices.LogoutDevice(request, testDeviceID)

		require.NoError(t, err)
		assert.Empty(t, result.RevokedOnWhatsApp)
		assert.Equal(t, []string{testDeviceID}, result.DeletedLocally)
		assert.Equal(t, "error sending logout request: context canceled", result.WhatsAppError)
	})

	t.Run("WhatsApp confirms and the database refuses", func(t *testing.T) {
		link := newWhatsAppLink(t)
		link.answer = func(request *waBinary.Node) (waBinary.Node, bool) { return confirmation(request), true }
		client, devices := newLoggedInDevice(t, link)
		client.Store.Container = readOnlyContainer{client.Store.Container}

		result, err := devices.LogoutDevice(context.Background(), testDeviceID)

		require.ErrorContains(t, err, "revoked on WhatsApp: true")
		assert.Equal(t, []string{testDeviceID}, result.RevokedOnWhatsApp)
		assert.Empty(t, result.DeletedLocally)
	})
}

// Intent: the web page drops its selected device by the ID in the removal broadcast, so it has to be the
// slot's own ID when the logout named the slot by its number.
func TestLogoutByNumberBroadcastsSlotID(t *testing.T) {
	_, devices, _ := newPairedDevice(t)
	broadcasts := receiveBroadcast(t)

	_, err := devices.LogoutDevice(context.Background(), "6289605618749@s.whatsapp.net")

	require.NoError(t, err)
	removal := receive(t, broadcasts, "the removal to be broadcast")
	assert.Equal(t, testDeviceID, removal.Result.(map[string]any)["device_id"])
}

// Intent, from the bug this fixes: whatsmeow's own logout waits for a redial in progress, so one that
// WhatsApp accepts and never answers must not keep the session from being deleted. When WhatsApp answers
// after that, the redial logs nothing in, because its session is gone.
func TestLogoutDoesNotWaitForStuckRedial(t *testing.T) {
	link := newWhatsAppLink(t)
	link.abandoned = make(chan error, 1)
	_, devices := newLoggedInDevice(t, link)
	release := link.dial.hold(t)
	link.drop(t)
	receive(t, link.dial.reached, "the client to redial after the drop")
	receiveBroadcast(t)

	answers := make(chan domainDevice.LogoutResult, 1)
	go func() {
		result, err := devices.LogoutDevice(context.Background(), testDeviceID)
		assert.NoError(t, err)
		answers <- result
	}()

	result := receive(t, answers, "the logout to answer")
	assert.Equal(t, []string{testDeviceID}, result.DeletedLocally)
	assert.Equal(t, "websocket not connected", result.WhatsAppError)

	release()
	receive(t, link.abandoned, "the redial to end without a login")
}

// Intent, from the bug this fixes: a login that starts while its device is logged out does not stay connected
// when the device leaves the list. The logout read the client before the login built one.
func TestLogoutClosesLoginStartedMeanwhile(t *testing.T) {
	ctx := context.Background()
	newWhatsAppLink(t)
	_, container := newSavedSession(t)
	chats := &slowChatStorage{newChatStorage(t), checkpoint{reached: make(chan struct{}, 1)}}
	manager := whatsapp.NewDeviceManager(container, nil, chats)
	devices := NewDeviceService(manager)
	_, err := devices.AddDevice(ctx, "loja-nova")
	require.NoError(t, err)
	receiveBroadcast(t)

	release := chats.deletion.hold(t)
	loggedOut := make(chan error, 1)
	go func() {
		_, err := devices.LogoutDevice(ctx, "loja-nova")
		loggedOut <- err
	}()
	receive(t, chats.deletion.reached, "the logout to delete the chat data")
	instance, err := manager.EnsureClient(ctx, "loja-nova")
	require.NoError(t, err)
	client := instance.GetClient()
	t.Cleanup(client.Disconnect)
	require.NoError(t, client.Connect())
	release()

	require.NoError(t, receive(t, loggedOut, "the logout to answer"))
	require.False(t, client.IsConnected())
}

// slowChatStorage can hold a logout where it deletes the chat data.
type slowChatStorage struct {
	domainChatStorage.IChatStorageRepository
	deletion checkpoint
}

func (s *slowChatStorage) DeleteDeviceData(deviceID string) error {
	s.deletion.pass()
	return s.IChatStorageRepository.DeleteDeviceData(deviceID)
}

func newChatStorage(t *testing.T) domainChatStorage.IChatStorageRepository {
	t.Helper()
	uri := sqlite.FormatChatStorageURI("file:"+filepath.Join(t.TempDir(), "chatstorage.db"), true, true)
	db, err := sql.Open(sqlite.DriverName, uri)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	chats := chatstorage.NewStorageRepository(db)
	require.NoError(t, chats.InitializeSchema())
	return chats
}

func newLoggedInDevice(t *testing.T, link *whatsAppLink) (*whatsmeow.Client, domainDevice.IDeviceUsecase) {
	t.Helper()
	client, devices, logins := newPairedDevice(t)
	require.NoError(t, client.Connect())
	link.acceptLogin(t)
	receive(t, logins, "the client to see its login accepted")
	return client, devices
}

// confirmation is WhatsApp's answer to a logout request it carried out.
func confirmation(request *waBinary.Node) waBinary.Node {
	return waBinary.Node{Tag: "iq", Attrs: waBinary.Attrs{
		"id": request.Attrs["id"], "from": types.ServerJID, "type": "result",
	}}
}

// readOnlyContainer refuses to delete a session, as SQLite does on a disk mounted read-only.
type readOnlyContainer struct{ store.DeviceContainer }

func (readOnlyContainer) DeleteDevice(context.Context, *store.Device) error {
	return errors.New("attempt to write a readonly database")
}

// removedDevice returns the linked device a logout request asks WhatsApp to remove.
func removedDevice(request *waBinary.Node) string {
	removal := request.GetChildByTag("remove-companion-device")
	return removal.AttrGetter().JID("jid").String()
}

// receiveBroadcast stands in for the hub, which a logout waits for: it takes the next message.
func receiveBroadcast(t *testing.T) <-chan websocket.BroadcastMessage {
	t.Helper()
	received := make(chan websocket.BroadcastMessage, 1)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		select {
		case message := <-websocket.Broadcast:
			received <- message
		case <-done:
		}
	}()
	return received
}
