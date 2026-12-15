package whatsapp

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types/events"
)

// clientConnection is the gateway's own view of a client's WebSocket. whatsmeow's flags cannot
// back a device state: IsConnected waits for a lock that a redial holds from the dial to the
// end of the handshake, and IsLoggedIn stays true after the socket drops and while the next
// one is still logging in.
type clientConnection struct {
	socket atomic.Pointer[clientSocket] // the newest one, open or lost
}

type clientSocket struct {
	io.ReadWriteCloser
	openedAt time.Time
	lost     atomic.Bool
	loggedIn atomic.Bool
}

// Read sees every drop, because whatsmeow always has a read pending on an open socket.
func (s *clientSocket) Read(p []byte) (int, error) {
	n, err := s.ReadWriteCloser.Read(p)
	if err != nil {
		s.lost.Store(true)
	}
	return n, err
}

func (s *clientSocket) Close() error {
	s.lost.Store(true)
	return s.ReadWriteCloser.Close()
}

type observedTransport struct {
	http.RoundTripper
	connection *clientConnection
}

func (t observedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		return resp, err
	}
	if body, ok := resp.Body.(io.ReadWriteCloser); ok {
		socket := &clientSocket{ReadWriteCloser: body, openedAt: time.Now()}
		t.connection.socket.Store(socket)
		resp.Body = socket
	}
	return resp, nil
}

type clientConnectionKey struct{}

// configureClientNetwork routes client through the configured proxy and observes the WebSockets
// it opens. Call it before the client connects. The observation stays in place on an error,
// which only means that the proxy could not be set.
func configureClientNetwork(client *whatsmeow.Client) error {
	websocket := &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
	preLogin := &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
	client.SetWebsocketHTTPClient(websocket)
	client.SetPreLoginHTTPClient(preLogin)

	var err error
	if config.WhatsappProxyURL != "" {
		err = client.SetProxyAddress(config.WhatsappProxyURL, whatsmeow.SetProxyOptions{
			NoWebsocket: config.WhatsappProxyNoWebsocket,
			OnlyLogin:   config.WhatsappProxyOnlyLogin,
			NoMedia:     config.WhatsappProxyNoMedia,
		})
	}

	// SetProxyAddress replaces the transports inside these two clients, so they are wrapped
	// only after it.
	connection := &clientConnection{}
	websocket.Transport = observedTransport{websocket.Transport, connection}
	preLogin.Transport = observedTransport{preLogin.Transport, connection}

	client.AddEventHandler(func(evt any) {
		if _, ok := evt.(*events.Connected); ok {
			// Only a newer login writes this field concurrently, and then the current socket is
			// the one logging in, so either value gives the right answer.
			connection.confirmLogin(client.LastSuccessfulConnect)
		}
	})
	// The client moves between device instances, so its connection travels with it.
	client.BackgroundEventCtx = context.WithValue(client.BackgroundEventCtx, clientConnectionKey{}, connection)
	return err
}

// confirmLogin records that WhatsApp accepted the session at acceptedAt. whatsmeow announces
// that only after a few more queries, by when the socket may have dropped and been replaced by
// one that is still logging in.
func (c *clientConnection) confirmLogin(acceptedAt time.Time) {
	if socket := c.socket.Load(); socket != nil && !acceptedAt.Before(socket.openedAt) {
		socket.loggedIn.Store(true)
	}
}

func clientState(client *whatsmeow.Client) domainDevice.DeviceState {
	if client == nil {
		return domainDevice.DeviceStateDisconnected
	}
	connection, ok := client.BackgroundEventCtx.Value(clientConnectionKey{}).(*clientConnection)
	if !ok {
		return domainDevice.DeviceStateDisconnected
	}
	socket := connection.socket.Load()
	switch {
	case socket == nil || socket.lost.Load():
		return domainDevice.DeviceStateDisconnected
	case socket.loggedIn.Load() && client.IsLoggedIn():
		return domainDevice.DeviceStateLoggedIn
	default:
		return domainDevice.DeviceStateConnected
	}
}
