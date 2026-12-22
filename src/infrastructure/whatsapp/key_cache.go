package whatsapp

import (
	"context"
	"errors"

	"github.com/sirupsen/logrus"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
)

func attachKeysStore(ctx context.Context, main, keys *sqlstore.Container, device *store.Device) {
	if keys == nil {
		return
	}
	if device.ID == nil {
		device.Container = pairingContainer{main: main, keys: keys}
		return
	}
	if keysAreOnlyInMain(ctx, main, keys, device) {
		logrus.Infof("[KEYS] %s keeps its keys in the main database, where they have been since it was paired", device.ID)
		return
	}
	syncKeysDevice(ctx, main, keys, *device.ID)
	applyKeyCacheStore(device, sqlstore.NewSQLStore(keys, *device.ID))
}

func applyKeyCacheStore(device *store.Device, keyCacheStore store.AllSessionSpecificStores) {
	device.Identities = keyCacheStore
	device.Sessions = keyCacheStore
	device.PreKeys = keyCacheStore
	device.SenderKeys = keyCacheStore
	device.MsgSecrets = keyCacheStore
}

// keysAreOnlyInMain finds the sessions that would lose every key by moving to the keys database: the ones
// paired without DB_KEYS_URI, and the ones an earlier version paired, which used the main database until the
// first restart. When a database cannot be read the answer is no, since every newer session has its keys in
// the keys database.
func keysAreOnlyInMain(ctx context.Context, main, keys *sqlstore.Container, device *store.Device) bool {
	separate, err := hasKeys(ctx, keys, device)
	if err != nil {
		logrus.Errorf("[KEYS] Failed to look for the keys of %s in the keys database: %v", device.ID, err)
		return false
	}
	if separate {
		return false
	}
	inMain, err := hasKeys(ctx, main, device)
	if err != nil {
		logrus.Errorf("[KEYS] Failed to look for the keys of %s in the main database: %v", device.ID, err)
	}
	return inMain
}

// hasKeys looks for uploaded prekeys, without which no contact can start a conversation. Contacts can use up
// all of them between two connections, so it also looks for the conversation with the number's own phone,
// which gets a copy of every message sent.
func hasKeys(ctx context.Context, container *sqlstore.Container, device *store.Device) (bool, error) {
	keys := sqlstore.NewSQLStore(container, *device.ID)
	if uploaded, err := keys.UploadedPreKeyCount(ctx); err != nil || uploaded > 0 {
		return uploaded > 0, err
	}
	for _, phone := range []types.JID{device.GetLID(), device.GetJID()} {
		if found, err := keys.HasSession(ctx, phone.ToNonAD().SignalAddress().String()); err != nil || found {
			return found, err
		}
	}
	return false, nil
}

// pairingContainer saves a device that is being paired in both databases and gives it the keys database
// before whatsmeow stores its first key. The PairSuccess event would be too late: whatsmeow stores keys
// before it and goes on while it is handled.
type pairingContainer struct {
	main, keys *sqlstore.Container
}

func (c pairingContainer) PutDevice(ctx context.Context, device *store.Device) error {
	if device.Initialized {
		return c.main.PutDevice(ctx, device)
	}
	if err := c.saveSession(ctx, device); err != nil {
		// whatsmeow leaves the ID set, and with it this client refuses to show another QR code.
		device.ID, device.LID = nil, types.EmptyJID
		device.Container, device.Initialized = c, false
		return err
	}
	applyKeyCacheStore(device, sqlstore.NewSQLStore(c.keys, *device.ID))
	device.Container = c
	return nil
}

func (c pairingContainer) saveSession(ctx context.Context, device *store.Device) error {
	// Earlier versions left the keys of unlinked sessions behind, and WhatsApp can give the same JID again.
	if err := c.keys.DeleteDevice(ctx, device); err != nil {
		return err
	}
	err := c.main.PutDevice(ctx, device)
	if err == nil {
		err = c.keys.PutDevice(ctx, device)
	}
	if err != nil {
		// A row left in the main database would be listed as a paired number after a restart.
		return errors.Join(err, c.DeleteDevice(ctx, device))
	}
	return nil
}

func (c pairingContainer) DeleteDevice(ctx context.Context, device *store.Device) error {
	return errors.Join(c.main.DeleteDevice(ctx, device), c.keys.DeleteDevice(ctx, device))
}
