package whatsapp_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

const (
	storeName  = "Loja Exemplo"
	contactLID = "920000000977"
)

// Intent: chat_name of a message sent from the phone is the contact's name however the number's session was loaded,
// and the chat the message starts is not stored under the name of the number that sent it.
func TestSentMessageCarriesContactName(t *testing.T) {
	whatsapp.EnsureLogger()

	requireContactName := func(t *testing.T, chats domainChatStorage.IChatStorageRepository, client *whatsmeow.Client) {
		t.Helper()
		webhooks := receiveWebhooks(t)
		client.Store.PushName = storeName
		phone, lid := contactJIDs(t, client)

		sendFromPhone(client, lid, "3EB0A1B2C3D4E5F60720", "Oi, o pedido 1042 saiu para entrega")
		requireChatName(t, webhooks, nil)
		requireStoredName(t, chats, contactNumber)

		if _, _, err := client.Store.Contacts.PutPushName(t.Context(), lid, "Ana"); err != nil {
			t.Fatalf("store the contact's profile name: %v", err)
		}
		sendFromPhone(client, phone, "3EB0A1B2C3D4E5F60721", "Chega hoje até as 18h")
		requireChatName(t, webhooks, "Ana")
		requireStoredName(t, chats, "Ana")

		if err := client.Store.Contacts.PutContactName(t.Context(), phone, "Ana", "Ana Exemplo"); err != nil {
			t.Fatalf("save the contact in the address book: %v", err)
		}
		for id, chat := range map[string]types.JID{"3EB0A1B2C3D4E5F60722": lid, "3EB0A1B2C3D4E5F60723": phone} {
			sendFromPhone(client, chat, id, "Qualquer dúvida é só chamar")
			requireChatName(t, webhooks, "Ana Exemplo")
		}
	}

	t.Run("device paired in this run", func(t *testing.T) {
		sessions, chats := newStores(t)
		manager := whatsapp.NewDeviceManager(sessions, nil, chats)
		requireContactName(t, chats, pairDevice(t, manager, "loja", unlinkedNumber, 1))
	})

	t.Run("first device restored at start", func(t *testing.T) {
		sessions, chats := newStores(t)
		savePairedDevice(t, sessions, chats, unlinkedNumber)
		_, client := startGateway(t, sessions, nil, chats, unlinkedNumber)
		requireContactName(t, chats, client)
	})

	t.Run("later device restored at start", func(t *testing.T) {
		sessions, chats := newStores(t)
		savePairedDevice(t, sessions, chats, otherNumber)
		savePairedDevice(t, sessions, chats, unlinkedNumber)
		manager, _ := startGateway(t, sessions, nil, chats, otherNumber)
		requireContactName(t, chats, clientOf(t, manager, unlinkedNumber))
	})
}

// Intent: the name of the number that an earlier version left on a chat reaches no webhook, and the chat gets the
// contact's name when a message or the phone's history brings it.
func TestChatStoredUnderNumbersNameIsRenamed(t *testing.T) {
	whatsapp.EnsureLogger()
	phone := types.NewJID(contactNumber, types.DefaultUserServer)

	start := func(t *testing.T) (domainChatStorage.IChatStorageRepository, *whatsmeow.Client) {
		t.Helper()
		sessions, chats := newStores(t)
		savePairedDevice(t, sessions, chats, unlinkedNumber)
		if err := chats.StoreChat(&domainChatStorage.Chat{DeviceID: jidOf(unlinkedNumber), JID: jidOf(contactNumber), Name: storeName}); err != nil {
			t.Fatalf("store chat: %v", err)
		}
		_, client := startGateway(t, sessions, nil, chats, unlinkedNumber)
		client.Store.PushName = storeName
		return chats, client
	}

	t.Run("reaction sent from the phone", func(t *testing.T) {
		_, client := start(t)
		webhooks := receiveWebhooks(t)
		dispatchSent(client, phone, "3EB0A1B2C3D4E5F60724", &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
			Key: &waCommon.MessageKey{RemoteJID: proto.String(phone.String()), FromMe: proto.Bool(true), ID: proto.String("3EB0A1B2C3D4E5F60720")}, Text: proto.String("👍")}})
		requireChatName(t, webhooks, nil)
	})

	t.Run("message sent from the phone", func(t *testing.T) {
		chats, client := start(t)
		sendFromPhone(client, phone, "3EB0A1B2C3D4E5F60725", "Confirma para mim?")
		requireStoredName(t, chats, contactNumber)
	})

	t.Run("message sent through the API", func(t *testing.T) {
		chats, client := start(t)
		if err := client.Store.Contacts.PutContactName(t.Context(), phone, "Ana", "Ana Exemplo"); err != nil {
			t.Fatalf("save the contact in the address book: %v", err)
		}
		ctx := whatsapp.ContextWithDevice(t.Context(), whatsapp.NewDeviceInstance(unlinkedNumber, client, chats))
		if err := chats.StoreSentMessageWithContext(ctx, "3EB0A1B2C3D4E5F60728", jidOf(unlinkedNumber), phone.String(), "Pedido entregue", time.Date(2026, 12, 21, 18, 5, 0, 0, time.UTC), nil); err != nil {
			t.Fatalf("store the sent message: %v", err)
		}
		requireStoredName(t, chats, "Ana Exemplo")
	})

	t.Run("call from the contact", func(t *testing.T) {
		chats, client := start(t)
		client.DangerousInternals().DispatchEvent(&events.CallOffer{BasicCallMeta: types.BasicCallMeta{
			From: phone, CallCreator: phone, CallID: "A1B2C3D4E5F6071829", Timestamp: time.Date(2026, 12, 21, 18, 7, 0, 0, time.UTC)}})
		requireStoredName(t, chats, contactNumber)
	})

	t.Run("history with the contact's name", func(t *testing.T) {
		chats, client := start(t)
		syncHistory(t, client, phone, "Ana Exemplo")
		requireStoredName(t, chats, "Ana Exemplo")
	})
}

// Intent: the phone's history keeps the name of a stored chat, and chat_name uses it, also for the numbers whose
// storage is bound to another ID than the one the chat is stored under.
func TestHistoryKeepsStoredChatName(t *testing.T) {
	whatsapp.EnsureLogger()

	requireNameKept := func(t *testing.T, chats domainChatStorage.IChatStorageRepository, client *whatsmeow.Client) {
		t.Helper()
		phone, lid := contactJIDs(t, client)
		if err := chats.StoreChat(&domainChatStorage.Chat{DeviceID: jidOf(unlinkedNumber), JID: phone.String(), Name: "Ana Exemplo"}); err != nil {
			t.Fatalf("store chat: %v", err)
		}

		syncHistory(t, client, phone, "")
		requireStoredName(t, chats, "Ana Exemplo")

		webhooks := receiveWebhooks(t)
		sendFromPhone(client, lid, "3EB0A1B2C3D4E5F60727", "Saiu hoje cedo")
		requireChatName(t, webhooks, "Ana Exemplo")
	}

	t.Run("device paired in this run", func(t *testing.T) {
		sessions, chats := newStores(t)
		manager := whatsapp.NewDeviceManager(sessions, nil, chats)
		requireNameKept(t, chats, pairDevice(t, manager, "loja", unlinkedNumber, 1))
	})

	t.Run("first device restored at start", func(t *testing.T) {
		sessions, chats := newStores(t)
		savePairedDevice(t, sessions, chats, unlinkedNumber)
		_, client := startGateway(t, sessions, nil, chats, unlinkedNumber)
		requireNameKept(t, chats, client)
	})
}

// Intent: chat_name is left out when no name is known (docs/webhook-payload.md), also for a chat the history named by
// the digits of the contact's hidden identifier, before the gateway knew the phone number.
func TestHiddenIdentifierIsNotSentAsChatName(t *testing.T) {
	whatsapp.EnsureLogger()
	sessions, chats := newStores(t)
	savePairedDevice(t, sessions, chats, unlinkedNumber)
	_, client := startGateway(t, sessions, nil, chats, unlinkedNumber)
	syncHistory(t, client, types.NewJID(contactLID, types.HiddenUserServer), "")
	phone, lid := contactJIDs(t, client)
	if err := chats.MergeLIDChat(jidOf(unlinkedNumber), lid.String(), phone.String()); err != nil {
		t.Fatalf("join the contact's chats: %v", err)
	}
	webhooks := receiveWebhooks(t)

	sendFromPhone(client, lid, "3EB0A1B2C3D4E5F60729", "Bom dia, já saiu sim")

	requireChatName(t, webhooks, nil)
}

// Intent: in the chat a number has with itself the contact is the number, so its own name is the right one.
func TestOwnChatKeepsNumbersName(t *testing.T) {
	whatsapp.EnsureLogger()
	sessions, chats := newStores(t)
	savePairedDevice(t, sessions, chats, unlinkedNumber)
	_, client := startGateway(t, sessions, nil, chats, unlinkedNumber)
	client.Store.PushName = storeName
	webhooks := receiveWebhooks(t)

	sendFromPhone(client, types.NewJID(unlinkedNumber, types.DefaultUserServer), "3EB0A1B2C3D4E5F60726", "Lembrete: comprar etiquetas")

	requireChatName(t, webhooks, storeName)
}

// contactJIDs returns the contact's phone number and hidden identifier, which the number already knows to be one.
func contactJIDs(t *testing.T, client *whatsmeow.Client) (phone, lid types.JID) {
	t.Helper()
	phone, lid = types.NewJID(contactNumber, types.DefaultUserServer), types.NewJID(contactLID, types.HiddenUserServer)
	if err := client.Store.LIDs.PutLIDMapping(t.Context(), lid, phone); err != nil {
		t.Fatalf("link the contact's JIDs: %v", err)
	}
	return phone, lid
}

// receiveWebhooks makes the gateway send its webhooks to the test and returns their payloads.
func receiveWebhooks(t *testing.T) <-chan map[string]any {
	t.Helper()
	payloads := make(chan map[string]any, 10)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var webhook struct {
			Payload map[string]any `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&webhook); err != nil {
			t.Errorf("read webhook: %v", err)
		}
		payloads <- webhook.Payload
	}))
	original := config.WhatsappWebhook
	config.WhatsappWebhook = []string{server.URL}
	t.Cleanup(func() { config.WhatsappWebhook = original; server.Close() })
	return payloads
}

func requireChatName(t *testing.T, webhooks <-chan map[string]any, want any) {
	t.Helper()
	select {
	case payload := <-webhooks:
		if got := payload["chat_name"]; got != want {
			t.Fatalf("chat_name of %v = %v, want %v", payload["id"], got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the gateway sent no webhook")
	}
}

func requireStoredName(t *testing.T, chats domainChatStorage.IChatStorageRepository, want string) {
	t.Helper()
	chat, err := chats.GetChatByDevice(jidOf(unlinkedNumber), jidOf(contactNumber))
	if err != nil || chat == nil {
		t.Fatalf("stored chat = %v, error %v", chat, err)
	}
	if chat.Name != want {
		t.Fatalf("stored chat name = %q, want %q", chat.Name, want)
	}
}

func sendFromPhone(client *whatsmeow.Client, chat types.JID, id, text string) {
	dispatchSent(client, chat, id, &waE2E.Message{Conversation: proto.String(text)})
}

// dispatchSent hands the linked device a message the number's phone sent, which carries the number's own name.
func dispatchSent(client *whatsmeow.Client, chat types.JID, id string, message *waE2E.Message) {
	client.DangerousInternals().DispatchEvent(&events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: client.Store.ID.ToNonAD(), IsFromMe: true},
			ID:            id,
			PushName:      storeName,
			Timestamp:     time.Date(2026, 12, 21, 13, 12, 0, 0, time.UTC),
		},
		Message: message,
	})
}

// syncHistory hands the linked device one old message of the chat, as the phone's recent history does.
func syncHistory(t *testing.T, client *whatsmeow.Client, chat types.JID, name string) {
	t.Helper()
	original := config.PathStorages
	config.PathStorages = t.TempDir()
	t.Cleanup(func() { config.PathStorages = original })
	conversation := &waHistorySync.Conversation{ID: proto.String(chat.String()), Messages: []*waHistorySync.HistorySyncMsg{{Message: &waWeb.WebMessageInfo{
		Key:              &waCommon.MessageKey{RemoteJID: proto.String(chat.String()), FromMe: proto.Bool(false), ID: proto.String("3EB0A1B2C3D4E5F60701")},
		Message:          &waE2E.Message{Conversation: proto.String("Bom dia! O pedido 1042 já saiu?")},
		MessageTimestamp: proto.Uint64(uint64(time.Date(2026, 12, 20, 13, 12, 0, 0, time.UTC).Unix())),
	}}}}
	if name != "" {
		conversation.DisplayName = proto.String(name)
	}
	client.DangerousInternals().DispatchEvent(&events.HistorySync{Data: &waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_RECENT.Enum(), Conversations: []*waHistorySync.Conversation{conversation}}})
}
