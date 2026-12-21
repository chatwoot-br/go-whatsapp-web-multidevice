package whatsapp_test

import (
	"context"
	"slices"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
)

const contactSignalAddress = "5511900000001:0"

// Intent: unlinking a number on the phone deletes its keys from the separate keys store too, with those an
// earlier session left there. The keys of other numbers stay even when the main store lacks their session,
// since another gateway may share the database. The gateway builds the client of the first saved session by
// another path than the rest, and by the time it deletes the keys whatsmeow has usually deleted the session.
func TestPhoneLogoutDeletesKeysOfItsNumber(t *testing.T) {
	for name, test := range map[string]struct {
		saved       []string
		sessionGone bool
	}{
		"first saved session":     {saved: []string{unlinkedNumber, otherNumber}},
		"later saved session":     {saved: []string{otherNumber, unlinkedNumber}},
		"session already deleted": {saved: []string{unlinkedNumber, otherNumber}, sessionGone: true},
	} {
		t.Run(name, func(t *testing.T) {
			sessions, chats := newStores(t)
			keys, _ := newStores(t)
			for _, number := range test.saved {
				savePairedDevice(t, sessions, chats, number)
				saveKeys(t, keys, number, 1)
				saveKeys(t, keys, number, 2)
			}
			manager, _ := startGateway(t, sessions, keys, chats, test.saved[0])
			unlinked, err := manager.EnsureClient(context.Background(), unlinkedNumber)
			if err != nil {
				t.Fatalf("create client: %v", err)
			}
			if test.sessionGone {
				deleteSession(t, unlinked.GetClient())
			}

			unlinkOnPhone(t, unlinked.GetClient())

			requireKeys(t, keys, linkedDevice(otherNumber, 1), linkedDevice(otherNumber, 2))
		})
	}
}

// Intent: the keys of a session that is still linked stay when another session of its number is unlinked,
// or it could no longer read or send messages.
func TestPhoneLogoutKeepsKeysOfLinkedSessions(t *testing.T) {
	t.Run("on another device", func(t *testing.T) {
		sessions, chats := newStores(t)
		keys, _ := newStores(t)
		manager := whatsapp.NewDeviceManager(sessions, keys, chats)
		oldClient := pairDevice(t, manager, "loja-antiga", unlinkedNumber, 1)
		newClient := pairDevice(t, manager, "loja-nova", unlinkedNumber, 2)
		saveKeys(t, keys, unlinkedNumber, 1)
		saveKeys(t, keys, unlinkedNumber, 2)

		unlinkOnPhone(t, oldClient)
		requireKeys(t, keys, linkedDevice(unlinkedNumber, 2))

		unlinkOnPhone(t, newClient)
		requireKeys(t, keys)
	})

	// The gateway lists a number once, so its second saved session has no device until a later start.
	t.Run("on no listed device", func(t *testing.T) {
		sessions, chats := newStores(t)
		keys, _ := newStores(t)
		savePairedDevice(t, sessions, chats, unlinkedNumber)
		setSession(t, sessions.NewDevice(), unlinkedNumber, 2)
		saveKeys(t, keys, unlinkedNumber, 1)
		saveKeys(t, keys, unlinkedNumber, 2)
		_, client := startGateway(t, sessions, keys, chats, unlinkedNumber)
		deleteSession(t, client)

		unlinkOnPhone(t, client)

		requireKeys(t, keys, linkedDevice(unlinkedNumber, 2))
	})
}

func linkedDevice(number string, suffix uint16) types.JID {
	return types.JID{User: number, Device: suffix, Server: types.DefaultUserServer}
}

// saveKeys leaves the keys store as a linked device that has talked to a contact does.
func saveKeys(t *testing.T, keys *sqlstore.Container, number string, suffix uint16) {
	t.Helper()
	setSession(t, keys.NewDevice(), number, suffix)
	if err := sqlstore.NewSQLStore(keys, linkedDevice(number, suffix)).PutSession(context.Background(), contactSignalAddress, []byte("signal session")); err != nil {
		t.Fatalf("save keys: %v", err)
	}
}

// requireKeys checks which linked devices still have keys, among all that these tests save.
func requireKeys(t *testing.T, keys *sqlstore.Container, want ...types.JID) {
	t.Helper()
	for _, number := range []string{unlinkedNumber, otherNumber} {
		for suffix := uint16(1); suffix <= 2; suffix++ {
			device := linkedDevice(number, suffix)
			row, err := keys.GetDevice(context.Background(), device)
			if err != nil {
				t.Fatalf("read keys device: %v", err)
			}
			stored, err := sqlstore.NewSQLStore(keys, device).GetSession(context.Background(), contactSignalAddress)
			if err != nil {
				t.Fatalf("read keys: %v", err)
			}
			if wanted := slices.Contains(want, device); (row != nil) != wanted || (stored != nil) != wanted {
				t.Errorf("%s: device row stored %t, Signal session stored %t; want %t for both", device, row != nil, stored != nil, wanted)
			}
		}
	}
}
