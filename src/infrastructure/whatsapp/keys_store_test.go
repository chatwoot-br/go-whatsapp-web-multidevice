package whatsapp_test

import (
	"bytes"
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
)

// Intent: a restart after pairing a number, with a separate keys store, discards none of the keys saved since
// the pairing, which go to that store from the start. An update is such a restart, so it must find the keys
// where the earlier version left them: in the main store until its first restart, which left there keys that
// are out of date from then on. The gateway builds the client of the first saved session by another path than
// the rest.
func TestKeysSavedSincePairingOutliveRestart(t *testing.T) {
	ctx := context.Background()
	const current, outdated = "saved last", "saved before the first restart"
	numbers := []string{unlinkedNumber, otherNumber}

	for name, save := range map[string]func(t *testing.T, sessions, keys *sqlstore.Container){
		"paired by this version": func(t *testing.T, sessions, keys *sqlstore.Container) {
			_, chats := newStores(t)
			manager := whatsapp.NewDeviceManager(sessions, keys, chats)
			for _, number := range numbers {
				saveEveryKey(t, pairDevice(t, manager, number, number, 1).Store, current)
			}
			requireKeys(t, keys, linkedDevice(unlinkedNumber, 1), linkedDevice(otherNumber, 1))
		},
		"paired by an earlier version": func(t *testing.T, sessions, keys *sqlstore.Container) {
			for _, number := range numbers {
				inMain := sessions.NewDevice()
				setSession(t, inMain, number, 1)
				setSession(t, keys.NewDevice(), number, 1)
				saveEveryKey(t, inMain, current)
			}
		},
		"paired and restarted by an earlier version": func(t *testing.T, sessions, keys *sqlstore.Container) {
			for _, number := range numbers {
				inMain, separate := sessions.NewDevice(), keys.NewDevice()
				setSession(t, inMain, number, 1)
				setSession(t, separate, number, 1)
				saveEveryKey(t, inMain, outdated)
				saveEveryKey(t, separate, current)
			}
		},
		"restarted by an earlier version, every prekey used since": func(t *testing.T, sessions, keys *sqlstore.Container) {
			for i, number := range numbers {
				inMain, separate := sessions.NewDevice(), keys.NewDevice()
				phone := number + ":0"
				if i == 0 {
					inMain.LID = types.JID{User: "104857600000001", Device: 1, Server: types.HiddenUserServer}
					phone = "104857600000001_1:0"
				}
				setSession(t, inMain, number, 1)
				setSession(t, separate, number, 1)
				saveEveryKey(t, inMain, outdated)
				saveEveryKey(t, separate, current)
				if err := separate.PreKeys.RemovePreKey(ctx, 1); err != nil {
					t.Fatalf("use the prekey: %v", err)
				}
				if err := separate.Sessions.PutSession(ctx, phone, []byte("session with the phone")); err != nil {
					t.Fatalf("save the session with the phone: %v", err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			sessions, chats := newStores(t)
			keys, _ := newStores(t)
			save(t, sessions, keys)
			for _, number := range numbers {
				saveDeviceRecord(t, chats, number)
			}
			manager, _ := startGateway(t, sessions, keys, chats, numbers[0])

			for _, number := range numbers {
				requireEveryKey(t, manager, number, current)
			}
		})
	}
}

// Intent: a session paired now starts without the keys that an earlier version left in the keys store for an
// unlinked session of the same JID, or it would write to contacts with keys they no longer accept.
func TestPairingStartsWithoutKeysOfEarlierSession(t *testing.T) {
	sessions, chats := newStores(t)
	keys, _ := newStores(t)
	saveKeys(t, keys, unlinkedNumber, 1)

	client := pairDevice(t, whatsapp.NewDeviceManager(sessions, keys, chats), unlinkedNumber, unlinkedNumber, 1)

	if found, err := client.Store.Sessions.HasSession(context.Background(), contactSignalAddress); err != nil || found {
		t.Fatalf("the new session has the earlier one's keys: %t, %v", found, err)
	}
}

// Intent: a session whose keys cannot be saved is not left behind, since it would be listed after a restart
// and lose its keys. The same client pairs once the keys store works again, without restarting the gateway.
func TestPairingRefusedByKeysStoreCanBeRepeated(t *testing.T) {
	ctx := context.Background()
	sessions, chats := newStores(t)
	database, err := sql.Open(sqlite.DriverName, sqlite.FormatChatStorageURI("file:"+filepath.Join(t.TempDir(), "whatsapp-keys.db"), true, true))
	if err != nil {
		t.Fatalf("open keys store: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	keys := sqlstore.NewWithDB(database, sqlite.DriverName, nil)
	if err := keys.Upgrade(ctx); err != nil {
		t.Fatalf("create keys tables: %v", err)
	}
	if _, err := database.Exec("CREATE TRIGGER full BEFORE INSERT ON whatsmeow_device BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END"); err != nil {
		t.Fatalf("make the keys store refuse sessions: %v", err)
	}
	instance, err := whatsapp.NewDeviceManager(sessions, keys, chats).EnsureClient(ctx, unlinkedNumber)
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	client := instance.GetClient()

	jid := linkedDevice(unlinkedNumber, 1)
	client.Store.ID, client.Store.Account = &jid, linkedAccount()
	if err := client.Store.Save(ctx); err == nil {
		t.Fatal("the session was saved without its keys store")
	}
	if left, err := sessions.GetAllDevices(ctx); err != nil || len(left) != 0 {
		t.Fatalf("the refused pairing left %d sessions, %v", len(left), err)
	}
	// Only a client without an ID shows a QR code.
	if client.Store.ID != nil {
		t.Fatalf("the client still has the refused session %s", client.Store.ID)
	}

	if _, err := database.Exec("DROP TRIGGER full"); err != nil {
		t.Fatalf("make the keys store work again: %v", err)
	}
	setSession(t, client.Store, unlinkedNumber, 1)
	saveEveryKey(t, client.Store, "saved last")
	requireKeys(t, keys, linkedDevice(unlinkedNumber, 1))
}

// Intent: a pairing that whatsmeow gives up on, because WhatsApp never got the confirmation, leaves nothing in
// the keys store.
func TestAbandonedPairingLeavesNoKeys(t *testing.T) {
	sessions, chats := newStores(t)
	keys, _ := newStores(t)
	client := pairDevice(t, whatsapp.NewDeviceManager(sessions, keys, chats), unlinkedNumber, unlinkedNumber, 1)

	deleteSession(t, client)

	requireKeys(t, keys)
}

const keysGroup, keysMessage = "120363000000000001@g.us", "3EB0C767D26A1D8F1A01"

// saveEveryKey saves one key of each kind the separate store holds, marked so that the test can tell which
// store it came from.
func saveEveryKey(t *testing.T, device *store.Device, mark string) {
	t.Helper()
	ctx := context.Background()
	contact := types.NewJID("5511900000001", types.DefaultUserServer)
	if _, err := device.PreKeys.GenOnePreKey(ctx); err != nil {
		t.Fatalf("save prekey: %v", err)
	}
	if err := device.Sessions.PutSession(ctx, contactSignalAddress, []byte(mark)); err != nil {
		t.Fatalf("save session: %v", err)
	}
	if err := device.Identities.PutIdentity(ctx, contactSignalAddress, identityKey(mark)); err != nil {
		t.Fatalf("save identity: %v", err)
	}
	if err := device.SenderKeys.PutSenderKey(ctx, keysGroup, contactSignalAddress, []byte(mark)); err != nil {
		t.Fatalf("save group key: %v", err)
	}
	if err := device.MsgSecrets.PutMessageSecret(ctx, contact, contact, keysMessage, []byte(mark)); err != nil {
		t.Fatalf("save message secret: %v", err)
	}
}

func requireEveryKey(t *testing.T, manager *whatsapp.DeviceManager, number, mark string) {
	t.Helper()
	ctx := context.Background()
	instance, err := manager.EnsureClient(ctx, number)
	if err != nil {
		t.Fatalf("restore client: %v", err)
	}
	device := instance.GetClient().Store
	contact := types.NewJID("5511900000001", types.DefaultUserServer)
	session, err := device.Sessions.GetSession(ctx, contactSignalAddress)
	if err != nil || string(session) != mark {
		t.Errorf("%s: session with the contact is %q, %v; want %q", number, session, err, mark)
	}
	// A contact without a saved identity is trusted with any key, so only a refusal shows that one is saved.
	if trusted, err := device.Identities.IsTrustedIdentity(ctx, contactSignalAddress, identityKey("another identity")); err != nil || trusted {
		t.Errorf("%s: the contact's identity is not saved, %v", number, err)
	}
	if trusted, err := device.Identities.IsTrustedIdentity(ctx, contactSignalAddress, identityKey(mark)); err != nil || !trusted {
		t.Errorf("%s: the contact's identity is not the one %s, %v", number, mark, err)
	}
	if key, err := device.SenderKeys.GetSenderKey(ctx, keysGroup, contactSignalAddress); err != nil || string(key) != mark {
		t.Errorf("%s: group key is %q, %v; want %q", number, key, err, mark)
	}
	if secret, _, err := device.MsgSecrets.GetMessageSecret(ctx, contact, contact, keysMessage); err != nil || string(secret) != mark {
		t.Errorf("%s: message secret is %q, %v; want %q", number, secret, err, mark)
	}
}

func identityKey(mark string) (key [32]byte) {
	copy(key[:], bytes.Repeat([]byte(mark), 32))
	return key
}
