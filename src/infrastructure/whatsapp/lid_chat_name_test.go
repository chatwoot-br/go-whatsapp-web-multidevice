package whatsapp_test

import (
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// Intent (CHA-185): a chat the phone's history created by the contact's hidden identifier (LID) shows the contact's
// name, or the contact's phone number, once the gateway learns that number.
func TestHistoryChatByHiddenIdentifierIsNamedAfterContact(t *testing.T) {
	whatsapp.EnsureLogger()
	whatsapp.SetHistorySyncDebounceDelay(t, time.Millisecond)

	requireNamedAfterMerge := func(t *testing.T, chats domainChatStorage.IChatStorageRepository, client *whatsmeow.Client, want string) {
		t.Helper()
		webhooks := receiveWebhooks(t)
		phone, lid := types.NewJID(contactNumber, types.DefaultUserServer), types.NewJID(contactLID, types.HiddenUserServer)

		syncHistory(t, client, lid, "")
		requireHistorySyncComplete(t, webhooks)

		// The phone's next history chunk tells which number the hidden identifier is, and whatsmeow stores it.
		if err := client.Store.LIDs.PutLIDMapping(t.Context(), lid, phone); err != nil {
			t.Fatalf("link the contact's JIDs: %v", err)
		}
		client.DangerousInternals().DispatchEvent(&events.HistorySync{Data: &waHistorySync.HistorySync{
			SyncType: waHistorySync.HistorySync_PUSH_NAME.Enum()}})
		requireHistorySyncComplete(t, webhooks)

		requireStoredName(t, chats, want)
		if left, err := chats.GetLIDChats(jidOf(unlinkedNumber)); err != nil || len(left) != 0 {
			t.Fatalf("chats left under a hidden identifier = %v, error %v; want none", left, err)
		}
	}

	t.Run("contact without a name, device paired in this run", func(t *testing.T) {
		sessions, chats := newStores(t)
		manager := whatsapp.NewDeviceManager(sessions, nil, chats)
		requireNamedAfterMerge(t, chats, pairDevice(t, manager, "loja", unlinkedNumber, 1), contactNumber)
	})

	t.Run("contact without a name, first device restored at start", func(t *testing.T) {
		sessions, chats := newStores(t)
		savePairedDevice(t, sessions, chats, unlinkedNumber)
		_, client := startGateway(t, sessions, nil, chats, unlinkedNumber)
		requireNamedAfterMerge(t, chats, client, contactNumber)
	})

	t.Run("contact without a name, later device restored at start", func(t *testing.T) {
		sessions, chats := newStores(t)
		savePairedDevice(t, sessions, chats, otherNumber)
		savePairedDevice(t, sessions, chats, unlinkedNumber)
		manager, _ := startGateway(t, sessions, nil, chats, otherNumber)
		requireNamedAfterMerge(t, chats, clientOf(t, manager, unlinkedNumber), contactNumber)
	})

	t.Run("contact saved in the address book", func(t *testing.T) {
		sessions, chats := newStores(t)
		savePairedDevice(t, sessions, chats, unlinkedNumber)
		_, client := startGateway(t, sessions, nil, chats, unlinkedNumber)
		phone := types.NewJID(contactNumber, types.DefaultUserServer)
		if err := client.Store.Contacts.PutContactName(t.Context(), phone, "Ana", "Ana Exemplo"); err != nil {
			t.Fatalf("save the contact in the address book: %v", err)
		}
		requireNamedAfterMerge(t, chats, client, "Ana Exemplo")
	})
}

// Intent (CHA-185): a chat an earlier version left named after the digits of the contact's hidden identifier takes
// the contact's profile name from the contact's next message.
func TestMessageRenamesChatNamedAfterHiddenIdentifier(t *testing.T) {
	whatsapp.EnsureLogger()
	sessions, chats := newStores(t)
	savePairedDevice(t, sessions, chats, unlinkedNumber)
	if err := chats.StoreChat(&domainChatStorage.Chat{DeviceID: jidOf(unlinkedNumber), JID: jidOf(contactNumber), Name: contactLID}); err != nil {
		t.Fatalf("store chat: %v", err)
	}
	_, client := startGateway(t, sessions, nil, chats, unlinkedNumber)
	_, lid := contactJIDs(t, client)

	client.DangerousInternals().DispatchEvent(&events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: lid, Sender: lid},
			ID:            "3EB0A1B2C3D4E5F60740",
			PushName:      "Ana",
			Timestamp:     time.Date(2026, 12, 21, 18, 20, 0, 0, time.UTC),
		},
		Message: &waE2E.Message{Conversation: proto.String("Oi, o pedido 1042 chegou?")},
	})
	requireStoredName(t, chats, "Ana")
}

// requireHistorySyncComplete waits for the webhook the gateway sends once it has handled the phone's history.
func requireHistorySyncComplete(t *testing.T, webhooks <-chan map[string]any) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case payload := <-webhooks:
			if _, ok := payload["sync_type"]; ok {
				return
			}
		case <-deadline:
			t.Fatal("the gateway sent no history_sync_complete webhook")
		}
	}
}
