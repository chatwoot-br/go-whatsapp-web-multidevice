package usecase

import (
	"context"
	"math"
	"testing"

	domainApp "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/app"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/rest/helpers"
	waBinary "go.mau.fi/whatsmeow/binary"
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
