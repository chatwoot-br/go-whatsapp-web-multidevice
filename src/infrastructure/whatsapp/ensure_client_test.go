package whatsapp

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow"
)

// Intent, from the bug this fixes: two requests that arrive together for a device without a client use the
// same one. Two clients would log in with the same session, and the gateway exits when WhatsApp ends the
// first login as replaced. Before pairing, a phone could link the client that the device does not hold.
func TestSimultaneousRequestsShareOneClient(t *testing.T) {
	for name, deviceID := range map[string]string{
		"paired number":               "6281222222222@s.whatsapp.net",
		"device waiting to be paired": "new-shop",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			sessions, database := newLogoutStore(t, "6281222222222:23@s.whatsapp.net")
			manager := NewDeviceManager(sessions, nil, nil)
			_, err := manager.CreateDevice(ctx, deviceID)
			require.NoError(t, err)

			// Building a client starts by reading the saved sessions. While the test holds the only
			// database connection, no request can finish before the other one arrives.
			database.SetMaxOpenConns(1)
			held, err := database.Conn(ctx)
			require.NoError(t, err)
			clients := make([]*whatsmeow.Client, 2)
			var arrived, answered sync.WaitGroup
			for i := range clients {
				arrived.Add(1)
				answered.Go(func() {
					arrived.Done()
					instance, err := manager.EnsureClient(ctx, deviceID)
					if assert.NoError(t, err) {
						clients[i] = instance.GetClient()
					}
				})
			}
			arrived.Wait()
			require.NoError(t, held.Close())
			answered.Wait()

			require.NotNil(t, clients[0])
			assert.Same(t, clients[0], clients[1])
		})
	}
}
