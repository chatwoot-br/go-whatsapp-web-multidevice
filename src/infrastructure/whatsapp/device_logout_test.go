package whatsapp

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
)

const (
	shopNumber  = "6289605618701@s.whatsapp.net"
	shopSession = "6289605618701:1@s.whatsapp.net"
	// Same number, linked again as another device.
	shopSecondSession = "6289605618701:2@s.whatsapp.net"
	shopOldSession    = "6289605618701:3@s.whatsapp.net"
	otherNumber       = "6289605618702@s.whatsapp.net"
	otherSession      = "6289605618702:1@s.whatsapp.net"
	contactAddress    = "5511900000000:0"
)

// Intent, from the bug this fixes: a logout made while WhatsApp is unreachable deletes the session and
// keys of the slot's number whatever the slot is called, so a restart does not bring the device back.
func TestPurgeDeviceDeletesSessionOffline(t *testing.T) {
	for name, slot := range map[string]string{
		"digits":                    "6289605618701",
		"JID without device suffix": shopNumber,
		"JID with device suffix":    shopSession,
		"alias":                     "loja-exemplo",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			sessions, _ := newLogoutStore(t, shopSession, otherSession)
			keys, _ := newLogoutStore(t, shopSession, otherSession)
			manager := newPairedManager(t, sessions, keys, map[string]string{slot: shopNumber, "6289605618702": otherNumber})

			result, err := manager.PurgeDevice(ctx, slot)

			require.NoError(t, err)
			assert.Equal(t, domainDevice.LogoutResult{
				DeviceID:          slot,
				RevokedOnWhatsApp: []string{},
				DeletedLocally:    []string{shopSession},
				WhatsAppError:     "websocket not connected",
			}, result)
			for store, container := range map[string]*sqlstore.Container{"session store": sessions, "keys store": keys} {
				assert.Equal(t, []string{otherSession}, savedSessions(t, container), store)
				assert.False(t, hasSignalSession(t, container, shopSession), "%s still holds the number's keys", store)
				assert.True(t, hasSignalSession(t, container, otherSession), "%s lost the other number's keys", store)
			}

			restarted := NewDeviceManager(sessions, keys, nil)
			require.NoError(t, restarted.LoadExistingDevices(ctx))
			listed := restarted.ListDevices()
			require.Len(t, listed, 1)
			assert.Equal(t, otherNumber, listed[0].JID())
		})
	}
}

// Intent: deleting by number must not take the session of another slot paired with the same number, while
// an older session that no slot uses would bring the device back and goes with the slot's own.
func TestPurgeDeviceKeepsSessionOfAnotherSlot(t *testing.T) {
	ctx := context.Background()
	sessions, _ := newLogoutStore(t, shopSession)
	manager := newPairedManager(t, sessions, nil, map[string]string{"caixa": shopNumber})
	// The registry drops a second slot with the same number at start, so one only exists by pairing it later.
	pairAgain(t, manager, sessions, "balcao", shopSecondSession)
	saveSession(t, sessions, shopOldSession)

	result, err := manager.PurgeDevice(ctx, "caixa")

	require.NoError(t, err)
	assert.ElementsMatch(t, []string{shopSession, shopOldSession}, result.DeletedLocally)
	assert.Equal(t, []string{shopSecondSession}, savedSessions(t, sessions))
	other, listed := manager.GetDevice("balcao")
	require.True(t, listed)
	assert.Equal(t, shopSecondSession, other.GetClient().Store.ID.String())
}

// Intent: a slot can be logged out by the JID it is paired with, whatever its ID is. Answering that nothing
// was found would leave the number connected. A JID that names one session leaves other slots alone.
func TestPurgeDeviceFindsSlotByJID(t *testing.T) {
	for name, test := range map[string]struct{ jid, loggedOut, kept, keptSession string }{
		"number":             {otherNumber, "deposito", "caixa", shopSession},
		"session of a slot":  {shopSecondSession, "balcao", "deposito", otherSession},
		"session of no slot": {shopOldSession, shopOldSession, "balcao", shopSecondSession},
	} {
		t.Run(name, func(t *testing.T) {
			sessions, _ := newLogoutStore(t, shopSession, otherSession)
			manager := newPairedManager(t, sessions, nil, map[string]string{"caixa": shopNumber, "deposito": otherNumber})
			pairAgain(t, manager, sessions, "balcao", shopSecondSession)

			result, err := manager.PurgeDevice(context.Background(), test.jid)

			require.NoError(t, err)
			assert.Equal(t, test.loggedOut, result.DeviceID)
			_, listed := manager.GetDevice(test.loggedOut)
			assert.False(t, listed, "the slot is still listed")
			assert.Contains(t, savedSessions(t, sessions), test.keptSession)
			_, listed = manager.GetDevice(test.kept)
			assert.True(t, listed, "another slot was logged out")
		})
	}
}

// Intent: a logout only reports a deleted session when it is gone. When the database refuses, the slot
// stays listed so the logout can be repeated.
func TestPurgeDeviceKeepsSlotWhenDeletionFails(t *testing.T) {
	ctx := context.Background()
	sessions, database := newLogoutStore(t, shopSession)
	manager := newPairedManager(t, sessions, nil, map[string]string{"6289605618701": shopNumber})
	_, err := database.Exec(`CREATE TRIGGER refuse BEFORE DELETE ON whatsmeow_device BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	require.NoError(t, err)

	result, err := manager.PurgeDevice(ctx, "6289605618701")

	require.ErrorContains(t, err, "disk full")
	assert.Empty(t, result.DeletedLocally)
	assert.Equal(t, []string{shopSession}, savedSessions(t, sessions))
	_, listed := manager.GetDevice("6289605618701")
	require.True(t, listed, "the slot is gone while its session is still saved")

	_, err = database.Exec(`DROP TRIGGER refuse`)
	require.NoError(t, err)
	result, err = manager.PurgeDevice(ctx, "6289605618701")

	require.NoError(t, err)
	assert.Equal(t, []string{shopSession}, result.DeletedLocally)
	assert.Empty(t, savedSessions(t, sessions))
	_, listed = manager.GetDevice("6289605618701")
	assert.False(t, listed)
}

// newLogoutStore opens a session store that holds the given sessions, and the database under it.
func newLogoutStore(t *testing.T, jids ...string) (*sqlstore.Container, *sql.DB) {
	t.Helper()
	database, err := sql.Open(sqlite.DriverName, sqlite.FormatChatStorageURI("file:"+filepath.Join(t.TempDir(), "whatsmeow.db"), true, true))
	require.NoError(t, err)
	container := sqlstore.NewWithDB(database, sqlite.DriverName, nil)
	t.Cleanup(func() { _ = container.Close() })
	require.NoError(t, container.Upgrade(context.Background()))
	for _, jid := range jids {
		saveSession(t, container, jid)
	}
	return container, database
}

func saveSession(t *testing.T, container *sqlstore.Container, session string) {
	t.Helper()
	jid, err := types.ParseJID(session)
	require.NoError(t, err)
	require.NoError(t, newTestStoreDevice(container, jid, "Loja Exemplo").Save(context.Background()))
	require.NoError(t, sqlstore.NewSQLStore(container, jid).PutSession(context.Background(), contactAddress, []byte("signal session")))
}

// newPairedManager loads slots, given as slot ID to number, and builds their clients as the gateway does
// when it starts.
func newPairedManager(t *testing.T, sessions, keys *sqlstore.Container, slots map[string]string) *DeviceManager {
	t.Helper()
	manager := NewDeviceManager(sessions, keys, nil)
	var records []*domainChatStorage.DeviceRecord
	for slot, number := range slots {
		records = append(records, &domainChatStorage.DeviceRecord{DeviceID: slot, JID: number})
	}
	manager.loadFromRegistry(records)
	for slot := range slots {
		instance, err := manager.EnsureClient(context.Background(), slot)
		require.NoError(t, err)
		require.NotNil(t, instance.GetClient().Store.ID, "slot %s found no saved session", slot)
	}
	return manager
}

// pairAgain gives a new slot a session, as scanning its QR code does.
func pairAgain(t *testing.T, manager *DeviceManager, container *sqlstore.Container, slot, session string) {
	t.Helper()
	_, err := manager.CreateDevice(context.Background(), slot)
	require.NoError(t, err)
	instance, err := manager.EnsureClient(context.Background(), slot)
	require.NoError(t, err)
	jid, err := types.ParseJID(session)
	require.NoError(t, err)
	paired := instance.GetClient().Store
	paired.ID, paired.Account = &jid, newTestStoreDevice(container, jid, "").Account
	require.NoError(t, paired.Save(context.Background()))
	instance.RefreshIdentity()
}

func savedSessions(t *testing.T, container *sqlstore.Container) []string {
	t.Helper()
	devices, err := container.GetAllDevices(context.Background())
	require.NoError(t, err)
	jids := make([]string, 0, len(devices))
	for _, device := range devices {
		jids = append(jids, device.ID.String())
	}
	slices.Sort(jids)
	return jids
}

func hasSignalSession(t *testing.T, container *sqlstore.Container, session string) bool {
	t.Helper()
	jid, err := types.ParseJID(session)
	require.NoError(t, err)
	stored, err := sqlstore.NewSQLStore(container, jid).GetSession(context.Background(), contactAddress)
	require.NoError(t, err)
	return stored != nil
}
