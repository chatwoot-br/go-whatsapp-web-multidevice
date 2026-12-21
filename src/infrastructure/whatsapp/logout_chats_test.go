package whatsapp_test

import (
	"context"
	"errors"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

const (
	contact    = "5511900000001@s.whatsapp.net"
	receivedID = "3EB0C767D26A1D8F1A02"
)

// Intent, from the bug this fixes: a logout asked of the gateway deletes the conversations of the device's
// number, whatever the device is called, and keeps those of the other numbers.
func TestLogoutDeletesChatsOfItsNumber(t *testing.T) {
	for name, deviceID := range map[string]string{
		"digits":                    unlinkedNumber,
		"alias":                     "loja-exemplo",
		"JID without device suffix": jidOf(unlinkedNumber),
		"JID with device suffix":    unlinkedNumber + ":1@s.whatsapp.net",
	} {
		t.Run(name, func(t *testing.T) {
			sessions, chats := newStores(t)
			manager := whatsapp.NewDeviceManager(sessions, nil, chats)
			pairDevice(t, manager, deviceID, unlinkedNumber, 1)
			pairDevice(t, manager, "filial", otherNumber, 1)
			receiveMessage(t, manager, deviceID)
			receiveMessage(t, manager, "filial")
			requireMessage(t, chats, unlinkedNumber, true)

			if _, err := manager.PurgeDevice(context.Background(), deviceID); err != nil {
				t.Fatalf("log out: %v", err)
			}

			requireMessage(t, chats, unlinkedNumber, false)
			requireMessage(t, chats, otherNumber, true)
		})
	}
}

// Intent: two devices with the same number share its conversations, so a logout keeps them while the other
// device is linked. The logout of the last one deletes them.
func TestLogoutKeepsChatsOfNumberLinkedOnAnotherDevice(t *testing.T) {
	for name, firstOut := range map[string]string{
		"first out has an alias":              "loja-antiga",
		"first out is named after the number": jidOf(unlinkedNumber),
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			sessions, chats := newStores(t)
			manager := whatsapp.NewDeviceManager(sessions, nil, chats)
			pairDevice(t, manager, firstOut, unlinkedNumber, 1)
			pairDevice(t, manager, "loja-nova", unlinkedNumber, 2)
			receiveMessage(t, manager, firstOut)

			if _, err := manager.PurgeDevice(ctx, firstOut); err != nil {
				t.Fatalf("log the first device out: %v", err)
			}
			requireMessage(t, chats, unlinkedNumber, true)

			if _, err := manager.PurgeDevice(ctx, "loja-nova"); err != nil {
				t.Fatalf("log the last device out: %v", err)
			}
			requireMessage(t, chats, unlinkedNumber, false)
		})
	}
}

// Intent: when the conversations cannot be deleted, the logout says so and the device stays listed. Its
// number is then still known, so repeating the logout deletes them, and the device can be paired again.
func TestLogoutCanBeRepeatedWhenChatsAreNotDeleted(t *testing.T) {
	ctx := context.Background()
	sessions, chats := newStores(t)
	storage := &refusingStorage{IChatStorageRepository: chats, refuse: errors.New("disk full")}
	manager := whatsapp.NewDeviceManager(sessions, nil, storage)
	pairDevice(t, manager, "loja-exemplo", unlinkedNumber, 1)
	receiveMessage(t, manager, "loja-exemplo")

	if _, err := manager.PurgeDevice(ctx, "loja-exemplo"); !errors.Is(err, storage.refuse) {
		t.Fatalf("the logout answered %v, want the reason the conversations are still stored", err)
	}
	requireMessage(t, chats, unlinkedNumber, true)
	requireListed(t, "after the refused deletion", manager, "loja-exemplo")
	instance, err := manager.EnsureClient(ctx, "loja-exemplo")
	if err != nil {
		t.Fatalf("create a client to pair again: %v", err)
	}
	if instance.GetClient().Store.Deleted {
		t.Fatal("the device kept the client of the deleted session, which cannot be paired")
	}

	storage.refuse = nil
	if _, err := manager.PurgeDevice(ctx, "loja-exemplo"); err != nil {
		t.Fatalf("repeat the logout: %v", err)
	}
	requireMessage(t, chats, unlinkedNumber, false)
	requireListed(t, "after the repeated logout", manager)
}

// refusingStorage refuses to delete conversations, as SQLite does on a full disk.
type refusingStorage struct {
	domainChatStorage.IChatStorageRepository
	refuse error
}

func (s *refusingStorage) DeleteDeviceData(deviceID string) error {
	if s.refuse != nil {
		return s.refuse
	}
	return s.IChatStorageRepository.DeleteDeviceData(deviceID)
}

// receiveMessage lets the gateway choose the owner it stores a message under, since that is what a logout
// has to find.
func receiveMessage(t *testing.T, manager *whatsapp.DeviceManager, deviceID string) {
	t.Helper()
	instance, listed := manager.GetDevice(deviceID)
	if !listed {
		t.Fatalf("device %s is not listed", deviceID)
	}
	from, err := types.ParseJID(contact)
	if err != nil {
		t.Fatalf("parse contact: %v", err)
	}
	err = instance.GetChatStorage().CreateMessage(whatsapp.ContextWithDevice(context.Background(), instance), &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: from, Sender: from},
			ID:            receivedID,
			PushName:      "Ana Exemplo",
			Timestamp:     time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC),
		},
		Message: &waE2E.Message{Conversation: proto.String("O pedido 1042 saiu para entrega?")},
	})
	if err != nil {
		t.Fatalf("store message: %v", err)
	}
}

func requireMessage(t *testing.T, chats domainChatStorage.IChatStorageRepository, number string, want bool) {
	t.Helper()
	chat, err := chats.GetChatByDevice(jidOf(number), contact)
	if err != nil {
		t.Fatalf("read chat: %v", err)
	}
	message, err := chats.GetMessageByIDAndDevice(jidOf(number), receivedID)
	if err != nil {
		t.Fatalf("read message: %v", err)
	}
	if (chat != nil) != want || (message != nil) != want {
		t.Fatalf("%s: chat stored %t, message stored %t; want %t for both", number, chat != nil, message != nil, want)
	}
}
