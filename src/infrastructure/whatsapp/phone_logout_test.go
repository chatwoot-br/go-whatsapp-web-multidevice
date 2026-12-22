package whatsapp_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/websocket"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const (
	unlinkedNumber = "6289605618701"
	otherNumber    = "6289605618702"
)

// Intent: unlinking a number on the phone deletes the conversations and Chatwoot links of that number
// and keeps those of the others, whatever its device is called and however its client was built.
func TestPhoneLogoutDeletesOnlyItsNumber(t *testing.T) {
	t.Run("device named freely and paired in this run", func(t *testing.T) {
		sessions, chats := newStores(t)
		manager := whatsapp.NewDeviceManager(sessions, nil, chats)
		client := pairDevice(t, manager, "loja", unlinkedNumber, 1)
		pairDevice(t, manager, "filial", otherNumber, 1)
		storeConversation(t, chats, unlinkedNumber)
		storeConversation(t, chats, otherNumber)

		unlinkOnPhone(t, client)

		requireConversation(t, chats, unlinkedNumber, false)
		requireConversation(t, chats, otherNumber, true)
	})

	t.Run("device restored at start", func(t *testing.T) {
		sessions, chats := newStores(t)
		for _, number := range []string{unlinkedNumber, otherNumber} {
			savePairedDevice(t, sessions, chats, number)
			storeConversation(t, chats, number)
		}
		_, client := startGateway(t, sessions, nil, chats, unlinkedNumber)

		unlinkOnPhone(t, client)

		requireConversation(t, chats, unlinkedNumber, false)
		requireConversation(t, chats, otherNumber, true)
	})
}

// Intent: a number unlinked on the phone leaves the device list and stays out after a restart, however its
// client was built. The other numbers stay listed.
func TestPhoneLogoutLeavesDeviceList(t *testing.T) {
	t.Run("device paired in this run", func(t *testing.T) {
		sessions, chats := newStores(t)
		savePairedDevice(t, sessions, chats, otherNumber)
		manager, _ := startGateway(t, sessions, nil, chats, otherNumber)
		client := pairDevice(t, manager, unlinkedNumber, unlinkedNumber, 1)

		requireUnlinkedLeavesList(t, sessions, chats, manager, client)
	})

	t.Run("device restored at start", func(t *testing.T) {
		sessions, chats := newStores(t)
		savePairedDevice(t, sessions, chats, unlinkedNumber)
		savePairedDevice(t, sessions, chats, otherNumber)
		manager, client := startGateway(t, sessions, nil, chats, unlinkedNumber)

		requireUnlinkedLeavesList(t, sessions, chats, manager, client)
	})
}

// Intent: a number paired again on another device is still linked when its old device is unlinked, so its
// conversations stay until the last device of that number is unlinked.
func TestPhoneLogoutKeepsNumberLinkedOnAnotherDevice(t *testing.T) {
	requireKeptUntilLast := func(t *testing.T, chats domainChatStorage.IChatStorageRepository, oldClient, newClient *whatsmeow.Client) {
		t.Helper()
		storeConversation(t, chats, unlinkedNumber)

		unlinkOnPhone(t, oldClient)
		requireConversation(t, chats, unlinkedNumber, true)

		unlinkOnPhone(t, newClient)
		requireConversation(t, chats, unlinkedNumber, false)
	}

	t.Run("old device paired in this run", func(t *testing.T) {
		sessions, chats := newStores(t)
		manager := whatsapp.NewDeviceManager(sessions, nil, chats)
		oldClient := pairDevice(t, manager, "loja-antiga", unlinkedNumber, 1)
		newClient := pairDevice(t, manager, "loja-nova", unlinkedNumber, 2)

		requireKeptUntilLast(t, chats, oldClient, newClient)
	})

	t.Run("old device restored at start", func(t *testing.T) {
		sessions, chats := newStores(t)
		savePairedDevice(t, sessions, chats, unlinkedNumber)
		manager, oldClient := startGateway(t, sessions, nil, chats, unlinkedNumber)
		newClient := pairDevice(t, manager, "loja-nova", unlinkedNumber, 2)

		requireKeptUntilLast(t, chats, oldClient, newClient)
	})
}

func jidOf(number string) string { return number + "@s.whatsapp.net" }

func newStores(t *testing.T) (*sqlstore.Container, domainChatStorage.IChatStorageRepository) {
	t.Helper()
	dir := t.TempDir()
	open := func(name string) string {
		return sqlite.FormatChatStorageURI("file:"+filepath.Join(dir, name), true, true)
	}
	sessions, err := sqlstore.New(context.Background(), sqlite.DriverName, open("whatsapp.db"), nil)
	if err != nil {
		t.Fatalf("create session store: %v", err)
	}
	t.Cleanup(func() { _ = sessions.Close() })
	db, err := sql.Open(sqlite.DriverName, open("chatstorage.db"))
	if err != nil {
		t.Fatalf("open chat storage: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	chats := chatstorage.NewStorageRepository(db)
	if err := chats.InitializeSchema(); err != nil {
		t.Fatalf("create chat tables: %v", err)
	}
	return sessions, chats
}

// setSession leaves a session as a scanned QR code does.
func setSession(t *testing.T, session *store.Device, number string, linkedDevice uint16) {
	t.Helper()
	jid := types.JID{User: number, Device: linkedDevice, Server: types.DefaultUserServer}
	session.ID = &jid
	session.Account = linkedAccount()
	if err := session.Save(context.Background()); err != nil {
		t.Fatalf("save session: %v", err)
	}
}

func linkedAccount() *waAdv.ADVSignedDeviceIdentity {
	return &waAdv.ADVSignedDeviceIdentity{
		Details:             []byte{1},
		AccountSignature:    make([]byte, 64),
		AccountSignatureKey: make([]byte, 32),
		DeviceSignature:     make([]byte, 64),
	}
}

// savePairedDevice leaves the stores as an earlier run that paired the number does, with the device named
// after the number, as Chatwoot does.
func savePairedDevice(t *testing.T, sessions *sqlstore.Container, chats domainChatStorage.IChatStorageRepository, number string) {
	t.Helper()
	setSession(t, sessions.NewDevice(), number, 1)
	saveDeviceRecord(t, chats, number)
}

func saveDeviceRecord(t *testing.T, chats domainChatStorage.IChatStorageRepository, number string) {
	t.Helper()
	if err := chats.SaveDeviceRecord(&domainChatStorage.DeviceRecord{DeviceID: number, JID: jidOf(number)}); err != nil {
		t.Fatalf("save device record: %v", err)
	}
}

// startGateway restores the saved devices and returns the client of the first saved session, which the
// gateway builds by another path than the rest.
func startGateway(t *testing.T, sessions, keys *sqlstore.Container, chats domainChatStorage.IChatStorageRepository, first string) (*whatsapp.DeviceManager, *whatsmeow.Client) {
	t.Helper()
	ctx := context.Background()
	whatsapp.ResetGlobalState()
	t.Cleanup(whatsapp.ResetGlobalState)
	client := whatsapp.InitWaCLI(ctx, sessions, keys, chats)
	if id := client.Store.ID; id == nil || id.User != first {
		t.Fatalf("the gateway starts with the client of %v, want %s", id, first)
	}
	manager := whatsapp.GetDeviceManager()
	if err := manager.LoadExistingDevices(ctx); err != nil {
		t.Fatalf("load devices: %v", err)
	}
	return manager, client
}

func requireUnlinkedLeavesList(t *testing.T, sessions *sqlstore.Container, chats domainChatStorage.IChatStorageRepository, manager *whatsapp.DeviceManager, client *whatsmeow.Client) {
	t.Helper()
	requireListed(t, "before the logout", manager, unlinkedNumber, otherNumber)

	unlinkOnPhone(t, client)
	requireListed(t, "after the logout", manager, otherNumber)

	deleteSession(t, client)
	restarted, _ := startGateway(t, sessions, nil, chats, otherNumber)
	requireListed(t, "after a restart", restarted, otherNumber)
}

func requireListed(t *testing.T, when string, manager *whatsapp.DeviceManager, want ...string) {
	t.Helper()
	var got []string
	for _, listed := range manager.ListDevices() {
		got = append(got, listed.ID())
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("listed devices %s are %v, want %v", when, got, want)
	}
}

func pairDevice(t *testing.T, manager *whatsapp.DeviceManager, deviceID, number string, linkedDevice uint16) *whatsmeow.Client {
	t.Helper()
	ctx := context.Background()
	if _, err := manager.CreateDevice(ctx, deviceID); err != nil {
		t.Fatalf("create device: %v", err)
	}
	instance, err := manager.EnsureClient(ctx, deviceID)
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	client := instance.GetClient()
	setSession(t, client.Store, number, linkedDevice)
	client.DangerousInternals().DispatchEvent(&events.Connected{})
	return client
}

// deleteSession deletes a session as whatsmeow does while it announces the logout. The gateway can handle the
// logout before or after it.
func deleteSession(t *testing.T, client *whatsmeow.Client) {
	t.Helper()
	if err := client.Store.Delete(context.Background()); err != nil {
		t.Fatalf("delete session: %v", err)
	}
}

// unlinkOnPhone sends the event alone. whatsmeow announces a logout before it deletes the session, so
// the gateway must not count on the session being gone.
func unlinkOnPhone(t *testing.T, client *whatsmeow.Client) {
	t.Helper()
	handled := make(chan struct{})
	go func() {
		defer close(handled)
		client.DangerousInternals().DispatchEvent(&events.LoggedOut{Reason: events.ConnectFailureLoggedOut})
	}()
	select {
	case message := <-websocket.Broadcast:
		if message.Code != "LOGOUT_COMPLETE" {
			t.Fatalf("the gateway announced %s, want LOGOUT_COMPLETE", message.Code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the gateway never finished the logout")
	}
	// The handler reads the session once more after the announcement, which a test that deletes the
	// session next must not race with.
	<-handled
}

func storeConversation(t *testing.T, chats domainChatStorage.IChatStorageRepository, number string) {
	t.Helper()
	const contact = "5511900000001@s.whatsapp.net"
	at := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)
	if err := chats.StoreChat(&domainChatStorage.Chat{DeviceID: jidOf(number), JID: contact, Name: "Ana Exemplo", LastMessageTime: at}); err != nil {
		t.Fatalf("store chat: %v", err)
	}
	if err := chats.UpsertChatwootMessageLink(&domainChatStorage.ChatwootMessageLink{
		DeviceID: jidOf(number), WhatsAppMessageID: "3EB0C767D26A1D8F1A01", WhatsAppChatJID: contact,
		ChatwootMessageID: 101, ChatwootConversationID: 11, Direction: "incoming",
	}); err != nil {
		t.Fatalf("store Chatwoot link: %v", err)
	}
}

func requireConversation(t *testing.T, chats domainChatStorage.IChatStorageRepository, number string, want bool) {
	t.Helper()
	chat, err := chats.GetChatByDevice(jidOf(number), "5511900000001@s.whatsapp.net")
	if err != nil {
		t.Fatalf("read chat: %v", err)
	}
	link, err := chats.GetChatwootMessageLinkByWhatsAppID(jidOf(number), "3EB0C767D26A1D8F1A01")
	if err != nil {
		t.Fatalf("read Chatwoot link: %v", err)
	}
	if (chat != nil) != want || (link != nil) != want {
		t.Fatalf("%s: chat stored %t, Chatwoot link stored %t; want %t for both", number, chat != nil, link != nil, want)
	}
}
