package usecase

import (
	"context"
	"testing"

	domainApp "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/app"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/rest/helpers"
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
