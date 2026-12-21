package whatsapp_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types/events"
)

type namedDevice struct {
	id     string
	number string
}

// Intent: a device created with the ID number@s.whatsapp.net is still a single device, with a single
// connection, after the gateway restarts. Two clients of one session make WhatsApp drop the first, and
// the gateway exits when that happens.
func TestDeviceNamedByJIDStaysSingleAfterRestart(t *testing.T) {
	const thirdNumber = "6289605618703"

	for name, devices := range map[string][]namedDevice{
		"named after its number, beside another device": {
			{jidOf(unlinkedNumber), unlinkedNumber},
			{"filial", otherNumber},
		},
		"named after its number and linked device": {
			{unlinkedNumber + ":1@s.whatsapp.net", unlinkedNumber},
		},
		"named with the ninth digit that the paired number lacks": {
			{jidOf("5511987654321"), "551187654321"},
		},
		"named after the number of an aliased device": {
			{jidOf(unlinkedNumber), otherNumber},
			{"filial", unlinkedNumber},
		},
		"named after the number of another device and never paired": {
			{jidOf("5511987654321"), "551187654321"},
			{jidOf("551187654321"), ""},
		},
		"named after the numbers of each other": {
			{jidOf(unlinkedNumber), otherNumber},
			{jidOf(otherNumber), unlinkedNumber},
		},
	} {
		t.Run(name, func(t *testing.T) {
			sessions, chats := newStores(t)
			manager := whatsapp.NewDeviceManager(sessions, nil, chats)
			for _, device := range devices {
				if device.number != "" {
					pairDevice(t, manager, device.id, device.number, 1)
				} else if _, err := manager.CreateDevice(context.Background(), device.id); err != nil {
					t.Fatalf("create device: %v", err)
				}
			}

			requireDevicesAfterRestart(t, sessions, chats, devices)
		})
	}

	t.Run("saved without its JID, as versions up to v8.9.0+6 did", func(t *testing.T) {
		sessions, chats := newStores(t)
		for _, number := range []string{unlinkedNumber, otherNumber} {
			setSession(t, sessions.NewDevice(), number, 1)
		}
		for _, record := range []domainChatStorage.DeviceRecord{
			{DeviceID: jidOf(unlinkedNumber)},
			{DeviceID: "filial", JID: jidOf(otherNumber)},
			{DeviceID: jidOf(thirdNumber)},
		} {
			if err := chats.SaveDeviceRecord(&record); err != nil {
				t.Fatalf("save device record: %v", err)
			}
		}

		requireDevicesAfterRestart(t, sessions, chats, []namedDevice{
			{jidOf(unlinkedNumber), unlinkedNumber},
			{"filial", otherNumber},
			{jidOf(thirdNumber), ""},
		})
	})
}

// requireDevicesAfterRestart starts the gateway on saved data and checks that it lists exactly these
// devices, each with its paired number, that none of them would connect a session a second time, and that
// connecting saves no other device.
func requireDevicesAfterRestart(t *testing.T, sessions *sqlstore.Container, chats domainChatStorage.IChatStorageRepository, want []namedDevice) {
	t.Helper()
	ctx := context.Background()
	whatsapp.ResetGlobalState()
	t.Cleanup(whatsapp.ResetGlobalState)
	startupClient := whatsapp.InitWaCLI(ctx, sessions, nil, chats)
	manager := whatsapp.GetDeviceManager()
	if err := manager.LoadExistingDevices(ctx); err != nil {
		t.Fatalf("load devices: %v", err)
	}

	var got []namedDevice
	for _, device := range manager.ListDevices() {
		got = append(got, namedDevice{device.ID(), strings.TrimSuffix(device.JID(), "@s.whatsapp.net")})
	}
	byID := func(a, b namedDevice) int { return strings.Compare(a.id, b.id) }
	slices.SortFunc(got, byID)
	want = slices.SortedFunc(slices.Values(want), byID)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("devices after the restart: %v, want %v", got, want)
	}

	for _, device := range want {
		instance, err := manager.EnsureClient(ctx, device.id)
		if err != nil {
			t.Fatalf("create client of %s: %v", device.id, err)
		}
		client := instance.GetClient()
		if device.number == "" {
			if client.Store.ID != nil {
				t.Fatalf("%s was never paired and would connect the session of %v", device.id, client.Store.ID)
			}
			continue
		}
		if client.Store.ID == nil || client.Store.ID.User != device.number {
			t.Fatalf("%s would connect the session of %v, want the one of %s", device.id, client.Store.ID, device.number)
		}
		if device.number == startupClient.Store.ID.User && client != startupClient {
			t.Fatalf("%s has a second client for the session the gateway started with", device.id)
		}
		client.DangerousInternals().DispatchEvent(&events.Connected{})
	}

	records, err := chats.ListDeviceRecords()
	if err != nil {
		t.Fatalf("list device records: %v", err)
	}
	got = nil
	for _, record := range records {
		got = append(got, namedDevice{record.DeviceID, strings.TrimSuffix(record.JID, "@s.whatsapp.net")})
	}
	slices.SortFunc(got, byID)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("devices saved once connected: %v, want %v", got, want)
	}
}
