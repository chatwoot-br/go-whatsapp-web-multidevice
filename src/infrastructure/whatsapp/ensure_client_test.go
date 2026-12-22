package whatsapp_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store/sqlstore"
)

const requestedNumber = "6289605618703"

// Intent, from the bug this fixes: two requests that arrive together for a device without a client use the
// same one. Two clients would log in with the same session, and the gateway exits when WhatsApp ends the
// first login as replaced. Before pairing, a phone could link the client that the device does not hold.
func TestSimultaneousRequestsShareOneClient(t *testing.T) {
	for name, deviceID := range map[string]string{
		"paired number":               jidOf(requestedNumber),
		"device waiting to be paired": "new-shop",
	} {
		t.Run(name, func(t *testing.T) {
			first, second := requestTogether(t, deviceID, nil)

			require.NoError(t, first.err)
			require.NoError(t, second.err)
			require.NotNil(t, first.client)
			assert.Same(t, first.client, second.client)
		})
	}
}

// Intent, from the bug this fixes: a removal that comes between two simultaneous requests and their client
// reaches both. Either of them could connect a number that is no longer listed, which nobody can stop.
func TestRemovalReachesSimultaneousRequests(t *testing.T) {
	deviceID := jidOf(requestedNumber)
	first, second := requestTogether(t, deviceID, func(manager *whatsapp.DeviceManager) { manager.RemoveDevice(deviceID) })

	assert.Error(t, first.err, "the first request got a client of the removed device")
	assert.Error(t, second.err, "the second request got a client of the removed device")
}

type clientAnswer struct {
	client *whatsmeow.Client
	err    error
}

// requestTogether asks twice for the client of a listed device that has none, and runs meanwhile, if given,
// after both requests found the device and before either gets a client.
func requestTogether(t *testing.T, deviceID string, meanwhile func(*whatsapp.DeviceManager)) (first, second clientAnswer) {
	t.Helper()
	ctx := context.Background()
	_, chats := newStores(t)
	database, err := sql.Open(sqlite.DriverName, sqlite.FormatChatStorageURI("file:"+filepath.Join(t.TempDir(), "whatsapp.db"), true, true))
	require.NoError(t, err)
	sessions := sqlstore.NewWithDB(database, sqlite.DriverName, nil)
	t.Cleanup(func() { _ = sessions.Close() })
	require.NoError(t, sessions.Upgrade(ctx))
	setSession(t, sessions.NewDevice(), requestedNumber, 1)
	manager := whatsapp.NewDeviceManager(sessions, nil, chats)
	device, err := manager.CreateDevice(ctx, deviceID)
	require.NoError(t, err)

	// Building a client starts by reading the saved sessions, which waits for the only database connection.
	database.SetMaxOpenConns(1)
	held, err := database.Conn(ctx)
	require.NoError(t, err)
	var answered sync.WaitGroup
	for _, answer := range []*clientAnswer{&first, &second} {
		// Finding a device without a chat storage gives it one, which shows that the request got that far.
		device.SetChatStorage(nil)
		answered.Go(func() {
			instance, err := manager.EnsureClient(ctx, deviceID)
			if answer.err = err; err == nil {
				answer.client = instance.GetClient()
			}
		})
		require.Eventually(t, func() bool { return device.GetChatStorage() != nil }, 5*time.Second, time.Millisecond)
	}
	if meanwhile != nil {
		meanwhile(manager)
	}
	require.NoError(t, held.Close())
	answered.Wait()
	return first, second
}
