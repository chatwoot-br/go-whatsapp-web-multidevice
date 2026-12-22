package usecase

import (
	"context"
	"math"
	"testing"
	"time"

	domainApp "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/app"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/rest/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/store"
)

// Intent: a paired number keeps trying to connect by itself after a reconnect request or the
// gateway's own start fails during a WhatsApp outage. Asking for a QR code dials for it too.
func TestPairedDeviceReturnsAfterFailedDial(t *testing.T) {
	ctx := context.Background()
	for name, dial := range map[string]func(*testing.T, *whatsapp.DeviceManager, domainApp.IAppUsecase){
		"reconnect request": func(t *testing.T, manager *whatsapp.DeviceManager, _ domainApp.IAppUsecase) {
			if err := NewDeviceService(manager).ReconnectDevice(ctx, testDeviceID); err == nil {
				t.Fatal("the request reported success during the outage")
			}
		},
		"gateway start": func(_ *testing.T, _ *whatsapp.DeviceManager, app domainApp.IAppUsecase) {
			helpers.SetAutoConnectAfterBooting(app)
		},
		"QR request": func(t *testing.T, _ *whatsapp.DeviceManager, app domainApp.IAppUsecase) {
			if _, err := app.Login(ctx, testDeviceID); err == nil {
				t.Fatal("the request reported success during the outage")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			link := newWhatsAppLink(t)
			_, manager, logins := newPairedManager(t)

			// One refusal for the request and one for the first retry, so a single retry is not enough.
			link.refusals.Store(2)
			dial(t, manager, NewAppService(nil, manager))

			link.acceptLogin(t)
			receive(t, logins, "the number to log in by itself")
		})
	}
}

// Intent: a paired number whose reconnection fails after WhatsApp itself asks for it, with stream error
// 515, keeps trying by itself until it is back.
func TestPairedDeviceReturnsAfterWhatsAppAsksToReconnect(t *testing.T) {
	link := newWhatsAppLink(t)
	client, _, logins := newPairedManager(t)
	if err := client.Connect(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	send := link.acceptLogin(t)
	receive(t, logins, "the number to log in")

	// One refusal for the first dial and one for the first retry, so a single retry is not enough.
	link.refusals.Store(2)
	if err := send(waBinary.Node{Tag: "stream:error", Attrs: waBinary.Attrs{"code": "515"}}); err != nil {
		t.Fatalf("ask to reconnect: %v", err)
	}

	link.acceptLogin(t)
	receive(t, logins, "the number to log in again by itself")
}

// Intent: a number removed while offline stops trying to connect. It would otherwise come back after
// the outage and forward its messages with no device in the list to show it.
func TestRemovingOfflineDeviceEndsItsRetries(t *testing.T) {
	link := newWhatsAppLink(t)
	client, manager, _ := newPairedManager(t)
	link.refusals.Store(math.MaxInt32)
	release := link.dial.hold(t)

	ended := make(chan struct{})
	go func() {
		client.DangerousInternals().AutoReconnect(context.Background())
		close(ended)
	}()
	receive(t, link.dial.reached, "the number to retry")
	release()

	if err := NewDeviceService(manager).RemoveDevice(context.Background(), testDeviceID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	receive(t, ended, "the retries to end")
}

// Intent: a number removed from the list has no connection left, and the five-minute check cannot give it
// a new one. Its session stays saved, so adding the number again connects it without another pairing.
func TestRemovedDeviceStaysDisconnected(t *testing.T) {
	ctx := context.Background()
	link := newWhatsAppLink(t)
	client, manager, logins := newPairedManager(t)
	require.NoError(t, client.Connect())
	link.acceptLogin(t)
	receive(t, logins, "the number to log in")

	require.NoError(t, NewDeviceService(manager).RemoveDevice(ctx, testDeviceID))
	require.False(t, client.IsConnected(), "the number stayed connected after its removal")
	// The check keeps the client it was given when the gateway started.
	require.ErrorIs(t, client.Connect(), store.ErrDeviceDeleted, "the five-minute check dialed for a removed number")

	instance, err := manager.EnsureClient(ctx, testDeviceID)
	require.NoError(t, err)
	again := instance.GetClient()
	t.Cleanup(again.Disconnect)
	require.NotNil(t, again.Store.ID, "the removal deleted the saved session")
	require.NoError(t, again.Connect())
}

// Intent, from the bug this fixes: Disconnect waits for a redial in progress, for as long as WhatsApp takes
// to answer it. The removal does not. The late answer gets no login, because the number may have been added
// again by then and the gateway exits when a second login replaces the first.
func TestRemovalDoesNotWaitForStuckRedial(t *testing.T) {
	ctx := context.Background()
	removeDuringRedial := func(t *testing.T) (link *whatsAppLink, devices domainDevice.IDeviceUsecase, answerRedial func(), removed chan error) {
		link = newWhatsAppLink(t)
		link.abandoned = make(chan error, 1)
		_, devices = newLoggedInDevice(t, link)
		answerRedial = link.dial.hold(t)
		link.drop(t)
		receive(t, link.dial.reached, "the client to redial after the drop")

		removed = make(chan error, 1)
		go func() { removed <- devices.RemoveDevice(ctx, testDeviceID) }()
		require.Eventually(t, func() bool {
			listed, err := devices.ListDevices(ctx)
			return err == nil && len(listed) == 0
		}, testWait, time.Millisecond)
		_, err := devices.AddDevice(ctx, testDeviceID)
		require.NoError(t, err)
		require.Empty(t, removed, "the number left the list only when the removal ended")
		return link, devices, answerRedial, removed
	}

	t.Run("answered after the removal", func(t *testing.T) {
		link, devices, answerRedial, removed := removeDuringRedial(t)

		require.NoError(t, receive(t, removed, "the removal to answer"))
		answerRedial()
		receive(t, link.abandoned, "the redial to end without a login")

		listed, err := devices.ListDevices(ctx)
		require.NoError(t, err)
		require.Len(t, listed, 1, "the removal took the number added again off the list")
	})

	t.Run("answered during the removal", func(t *testing.T) {
		link, _, answerRedial, removed := removeDuringRedial(t)

		answerRedial()
		receive(t, link.abandoned, "the redial to end without a login")
		require.NoError(t, receive(t, removed, "the removal to answer"))
	})
}

// Intent, from the bug this fixes: a number removed while a reconnect is still building its client does not
// connect. The removal finds no client to close, and nothing would show the number until a restart.
func TestRemovalDuringReconnectPreventsTheDial(t *testing.T) {
	ctx := context.Background()
	newWhatsAppLink(t)
	db, container := newSavedSession(t)
	manager := whatsapp.NewDeviceManager(container, nil, nil)
	devices := NewDeviceService(manager)
	_, err := devices.AddDevice(ctx, testDeviceID)
	require.NoError(t, err)

	// Building the client starts by reading the session, which waits for the only database connection.
	db.SetMaxOpenConns(1)
	held, err := db.Conn(ctx)
	require.NoError(t, err)
	reconnected := make(chan error, 1)
	go func() { reconnected <- NewAppService(nil, manager).Reconnect(ctx, testDeviceID) }()
	require.Eventually(t, func() bool { return db.Stats().WaitCount > 0 }, testWait, time.Millisecond)

	require.NoError(t, devices.RemoveDevice(ctx, testDeviceID))
	require.NoError(t, held.Close())
	require.Error(t, receive(t, reconnected, "the reconnect to answer"), "the removed number connected")
}

// Intent: the gateway's start dials its numbers one by one from a list it read before. One removed before
// its turn stays off the list and is not dialed.
func TestStartSkipsRemovedDevice(t *testing.T) {
	ctx := context.Background()
	newWhatsAppLink(t)
	_, manager, _ := newPairedManager(t)
	require.NoError(t, NewDeviceService(manager).RemoveDevice(ctx, testDeviceID))

	assert.Error(t, NewAppService(nil, manager).Reconnect(ctx, testDeviceID))
	assert.Empty(t, manager.ListDevices())
}

// Intent: of two requests that connect a number at once, the one that comes second finds it connected. It
// answers as a success and leaves that connection open.
func TestSecondRequestUsesTheOpenConnection(t *testing.T) {
	link := newWhatsAppLink(t)
	client, _, logins := newPairedManager(t)
	if err := whatsapp.ConnectAndKeepTrying(client); err != nil {
		t.Fatalf("first request: %v", err)
	}
	link.acceptLogin(t)
	receive(t, logins, "the number to log in")

	if err := whatsapp.ConnectAndKeepTrying(client); err != nil {
		t.Fatalf("second request: %v", err)
	}
	if !client.IsConnected() {
		t.Fatal("the second request closed the connection of the first")
	}
}
