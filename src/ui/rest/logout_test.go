package rest

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/rest/middleware"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/websocket"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/usecase"
	"github.com/gofiber/fiber/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
)

// Intent: both logout endpoints answer an offline logout with what was deleted from this server and what
// WhatsApp did not revoke, under names that API clients read.
func TestLogoutAnswerOffline(t *testing.T) {
	for name, request := range map[string]*http.Request{
		"device endpoint": httptest.NewRequest(http.MethodPost, "/devices/6289605618701/logout", nil),
		"app endpoint":    httptest.NewRequest(http.MethodGet, "/app/logout?device_id=6289605618701", nil),
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			sessions, storage := newPairedSlot(t, "6289605618701", "6289605618701:1@s.whatsapp.net")
			manager := whatsapp.NewDeviceManager(sessions, nil, storage)
			require.NoError(t, manager.LoadExistingDevices(ctx))
			_, err := manager.EnsureClient(ctx, "6289605618701")
			require.NoError(t, err)

			app := fiber.New()
			app.Use(middleware.Recovery())
			InitRestDevice(app, usecase.NewDeviceService(manager))
			InitRestApp(app.Group("", middleware.DeviceMiddleware(manager)), usecase.NewAppService(storage, manager))
			// A logout answers only after its broadcast is received. No request is still running at the end.
			done := make(chan struct{})
			t.Cleanup(func() { close(done) })
			go func() {
				select {
				case <-websocket.Broadcast:
				case <-done:
				}
			}()

			response, err := app.Test(request, 10_000)

			require.NoError(t, err)
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, response.StatusCode)
			assert.JSONEq(t, `{
				"code": "SUCCESS",
				"message": "Session deleted from this server, but WhatsApp did not confirm the logout. The phone may still list this device: remove it there, under Linked devices.",
				"results": {
					"device_id": "6289605618701",
					"revoked_on_whatsapp": [],
					"deleted_locally": ["6289605618701:1@s.whatsapp.net"],
					"whatsapp_error": "websocket not connected"
				}
			}`, string(body))
		})
	}
}

// newPairedSlot saves a slot and the session of the number it is paired with, as a gateway leaves them.
func newPairedSlot(t *testing.T, slot, session string) (*sqlstore.Container, domainChatStorage.IChatStorageRepository) {
	t.Helper()
	ctx := context.Background()
	folder := t.TempDir()
	sessions, err := sqlstore.New(ctx, sqlite.DriverName, sqlite.FormatChatStorageURI("file:"+filepath.Join(folder, "whatsapp.db"), true, true), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sessions.Close() })
	jid, err := types.ParseJID(session)
	require.NoError(t, err)
	device := sessions.NewDevice()
	device.ID = &jid
	device.Account = &waAdv.ADVSignedDeviceIdentity{
		Details:             []byte{1},
		AccountSignature:    make([]byte, 64),
		AccountSignatureKey: make([]byte, 32),
		DeviceSignature:     make([]byte, 64),
	}
	require.NoError(t, device.Save(ctx))

	chats, err := sql.Open(sqlite.DriverName, sqlite.FormatChatStorageURI("file:"+filepath.Join(folder, "chatstorage.db"), true, true))
	require.NoError(t, err)
	t.Cleanup(func() { _ = chats.Close() })
	storage := chatstorage.NewStorageRepository(chats)
	require.NoError(t, storage.InitializeSchema())
	require.NoError(t, storage.SaveDeviceRecord(&domainChatStorage.DeviceRecord{DeviceID: slot, JID: jid.ToNonAD().String()}))
	return sessions, storage
}
