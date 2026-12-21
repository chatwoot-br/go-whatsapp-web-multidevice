package whatsapp_test

import (
	"context"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

const contactNumber = "6281200000009"

// Intent: a message deleted with "Delete for me" on the phone leaves the gateway's storage however the
// number's session was loaded. The rest of the conversation stays.
func TestDeleteForMeDeletesStoredMessage(t *testing.T) {
	whatsapp.EnsureLogger()

	requireDeleted := func(t *testing.T, chats domainChatStorage.IChatStorageRepository, client *whatsmeow.Client) {
		t.Helper()
		const deleted, kept = "3EB0A1B2C3D4E5F60718", "3EB0A1B2C3D4E5F60719"
		receive(t, client, contactNumber, contactNumber, deleted, "Moro na Rua das Flores, 120")
		receive(t, client, contactNumber, contactNumber, kept, "Bom dia! O pedido 1042 já saiu?")
		requireStored(t, chats, unlinkedNumber, deleted, true)

		deleteForMe(client, contactNumber, deleted)

		requireStored(t, chats, unlinkedNumber, deleted, false)
		requireStored(t, chats, unlinkedNumber, kept, true)
	}

	t.Run("device paired in this run", func(t *testing.T) {
		sessions, chats := newStores(t)
		manager := whatsapp.NewDeviceManager(sessions, nil, chats)
		requireDeleted(t, chats, pairDevice(t, manager, "loja", unlinkedNumber, 1))
	})

	t.Run("first device restored at start", func(t *testing.T) {
		sessions, chats := newStores(t)
		savePairedDevice(t, sessions, chats, unlinkedNumber)
		_, client := startGateway(t, sessions, nil, chats, unlinkedNumber)
		requireDeleted(t, chats, client)
	})

	t.Run("later device restored at start", func(t *testing.T) {
		sessions, chats := newStores(t)
		savePairedDevice(t, sessions, chats, otherNumber)
		savePairedDevice(t, sessions, chats, unlinkedNumber)
		manager, _ := startGateway(t, sessions, nil, chats, otherNumber)
		requireDeleted(t, chats, clientOf(t, manager, unlinkedNumber))
	})
}

// Intent: "Delete for me" deletes only the copy of the number that asked, when both sides of the
// conversation are numbers on the same gateway.
func TestDeleteForMeKeepsOtherNumbersCopy(t *testing.T) {
	whatsapp.EnsureLogger()
	const message = "3EB0A1B2C3D4E5F60720"

	for _, test := range []struct{ deletes, contact string }{
		{unlinkedNumber, otherNumber},
		{otherNumber, unlinkedNumber},
	} {
		t.Run(test.deletes+" deletes", func(t *testing.T) {
			sessions, chats := newStores(t)
			manager := whatsapp.NewDeviceManager(sessions, nil, chats)
			sender := pairDevice(t, manager, "loja", unlinkedNumber, 1)
			recipient := pairDevice(t, manager, "filial", otherNumber, 1)
			receive(t, sender, otherNumber, unlinkedNumber, message, "Segue a nota do pedido 1042")
			receive(t, recipient, unlinkedNumber, unlinkedNumber, message, "Segue a nota do pedido 1042")
			client := map[string]*whatsmeow.Client{unlinkedNumber: sender, otherNumber: recipient}[test.deletes]

			deleteForMe(client, test.contact, message)

			requireStored(t, chats, test.deletes, message, false)
			requireStored(t, chats, test.contact, message, true)
		})
	}
}

// receive hands a linked device a message of the chat, as WhatsApp does for both sides of a conversation.
func receive(t *testing.T, client *whatsmeow.Client, chat, sender, id, text string) {
	t.Helper()
	client.DangerousInternals().DispatchEvent(&events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:     types.NewJID(chat, types.DefaultUserServer),
				Sender:   types.NewJID(sender, types.DefaultUserServer),
				IsFromMe: client.Store.ID.User == sender,
			},
			ID:        id,
			Timestamp: time.Date(2026, 12, 21, 13, 12, 0, 0, time.UTC),
		},
		Message: &waE2E.Message{Conversation: proto.String(text)},
	})
}

func deleteForMe(client *whatsmeow.Client, chat, id string) {
	client.DangerousInternals().DispatchEvent(&events.DeleteForMe{ChatJID: types.NewJID(chat, types.DefaultUserServer), MessageID: id})
}

func clientOf(t *testing.T, manager *whatsapp.DeviceManager, deviceID string) *whatsmeow.Client {
	t.Helper()
	instance, err := manager.EnsureClient(context.Background(), deviceID)
	if err != nil {
		t.Fatalf("client of %s: %v", deviceID, err)
	}
	return instance.GetClient()
}

func requireStored(t *testing.T, chats domainChatStorage.IChatStorageRepository, number, id string, want bool) {
	t.Helper()
	message, err := chats.GetMessageByIDAndDevice(jidOf(number), id)
	if err != nil {
		t.Fatalf("read message: %v", err)
	}
	if (message != nil) != want {
		t.Fatalf("message %s of %s stored %t, want %t", id, number, message != nil, want)
	}
}
