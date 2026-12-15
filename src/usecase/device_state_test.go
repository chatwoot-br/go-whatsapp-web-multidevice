package usecase

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/websocket/v2"
	"go.mau.fi/libsignal/ecc"
	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waCert"
	"go.mau.fi/whatsmeow/proto/waWa6"
	"go.mau.fi/whatsmeow/socket"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"go.mau.fi/whatsmeow/util/keys"
	"google.golang.org/protobuf/proto"
)

const (
	testDeviceID = "support-line"
	// testWait only bounds a failing run: every wait below ends on an event.
	testWait = 10 * time.Second
)

// Intent: a device whose WhatsApp connection dropped is never reported as logged_in, and
// reading its state does not wait for the redial.
func TestDeviceStateFollowsConnection(t *testing.T) {
	link := newWhatsAppLink(t)
	client, devices := newPairedDevice(t, link)

	if err := client.Connect(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	requireReportedState(t, devices, domainDevice.DeviceStateConnected)

	confirmLogin(client)
	requireReportedState(t, devices, domainDevice.DeviceStateLoggedIn)

	release := link.stallDials()
	link.drop(t)
	select {
	case <-link.stalled:
	case <-time.After(testWait):
		t.Fatal("the client never redialed after the drop")
	}
	requireReportedState(t, devices, domainDevice.DeviceStateDisconnected)

	release()
	if !client.WaitForConnection(testWait) {
		t.Fatal("the client never reconnected")
	}
	// A read may still answer for the redial that just ended, so recovery is eventual.
	deadline := time.Now().Add(testWait)
	for one, listed := readStates(t, devices); one != domainDevice.DeviceStateLoggedIn || listed != one; one, listed = readStates(t, devices) {
		if time.Now().After(deadline) {
			t.Fatalf("after the reconnect GetDevice reports %q and ListDevices %q, want both logged_in", one, listed)
		}
	}
}

// Intent: is_logged_in in the status answer keeps meaning that the session was authenticated,
// which callers read together with is_connected.
func TestGetStatusKeepsLoginFlagAfterDrop(t *testing.T) {
	link := newWhatsAppLink(t)
	client, devices := newPairedDevice(t, link)
	client.EnableAutoReconnect = false
	dropped := make(chan struct{})
	client.AddEventHandler(func(evt any) {
		if _, ok := evt.(*events.Disconnected); ok {
			close(dropped)
		}
	})

	if err := client.Connect(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	confirmLogin(client)
	link.drop(t)
	select {
	case <-dropped:
	case <-time.After(testWait):
		t.Fatal("the client never noticed the drop")
	}

	connected, loggedIn, err := devices.GetStatus(context.Background(), testDeviceID)
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if connected || !loggedIn {
		t.Fatalf("GetStatus = connected %t, logged in %t; want false, true", connected, loggedIn)
	}
}

func newPairedDevice(t *testing.T, link *whatsAppLink) (*whatsmeow.Client, domainDevice.IDeviceUsecase) {
	t.Helper()
	jid := types.NewADJID("6289605618749", 0, 1)
	session := *store.NoopDevice
	session.ID = &jid
	session.NoiseKey = keys.NewKeyPair()

	ctx, cancel := context.WithCancel(context.Background())
	client := whatsmeow.NewClient(&session, nil)
	client.BackgroundEventCtx = ctx
	client.SetWebsocketHTTPClient(&http.Client{Transport: &http.Transport{DialTLSContext: link.dial}})
	t.Cleanup(func() {
		cancel()
		client.Disconnect()
	})

	manager := whatsapp.NewDeviceManager(nil, nil, nil)
	manager.AddDevice(whatsapp.NewDeviceInstance(testDeviceID, client, nil))
	return client, NewDeviceService(manager)
}

// confirmLogin hands the client the <success> stanza WhatsApp sends once it accepts a session.
// Its context is over because the client follows up with queries the local server never answers.
func confirmLogin(client *whatsmeow.Client) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client.DangerousInternals().HandleConnectSuccess(ctx, &waBinary.Node{Tag: "success"})
}

func requireReportedState(t *testing.T, devices domainDevice.IDeviceUsecase, want domainDevice.DeviceState) {
	t.Helper()
	if one, listed := readStates(t, devices); one != want || listed != want {
		t.Fatalf("GetDevice reports %q and ListDevices %q, want both %q", one, listed, want)
	}
}

// readStates fails the test if a read is still waiting after testWait.
func readStates(t *testing.T, devices domainDevice.IDeviceUsecase) (one, listed domainDevice.DeviceState) {
	t.Helper()
	read := make(chan error, 1)
	go func() {
		device, err := devices.GetDevice(context.Background(), testDeviceID)
		if err != nil {
			read <- err
			return
		}
		all, err := devices.ListDevices(context.Background())
		if err == nil && len(all) != 1 {
			err = fmt.Errorf("ListDevices returned %d devices, want 1", len(all))
		}
		if err == nil {
			one, listed = device.State, all[0].State
		}
		read <- err
	}()
	select {
	case err := <-read:
		if err != nil {
			t.Fatal(err)
		}
		return one, listed
	case <-time.After(testWait):
		t.Fatal("reading the device state never returned")
		return "", ""
	}
}

// whatsAppLink is the network between a client and a local server that answers WhatsApp's
// handshake, so a test can cut the connection and stall the redial.
type whatsAppLink struct {
	server  string
	stalled chan struct{}

	mu   sync.Mutex
	conn net.Conn
	gate chan struct{}
}

func newWhatsAppLink(t *testing.T) *whatsAppLink {
	t.Helper()
	serverKey := keys.NewKeyPair()
	certificate := trustedCertificate(t, serverKey)

	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	app.Get("/ws/chat", websocket.New(func(conn *websocket.Conn) {
		if err := answerHandshake(conn, serverKey, certificate); err != nil {
			t.Errorf("stand-in handshake: %v", err)
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = app.Listener(listener) }()
	t.Cleanup(func() { _ = app.Shutdown() })

	return &whatsAppLink{server: listener.Addr().String(), stalled: make(chan struct{}, 1)}
}

func (l *whatsAppLink) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	l.mu.Lock()
	gate := l.gate
	l.mu.Unlock()
	if gate != nil {
		l.stalled <- struct{}{}
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", l.server)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.conn = conn
	return conn, nil
}

func (l *whatsAppLink) stallDials() (release func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	gate := make(chan struct{})
	l.gate = gate
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.gate = nil
		close(gate)
	}
}

func (l *whatsAppLink) drop(t *testing.T) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.conn.Close(); err != nil {
		t.Fatalf("drop: %v", err)
	}
}

// answerHandshake is the server's half of the Noise XX handshake in whatsmeow's doHandshake.
func answerHandshake(conn *websocket.Conn, serverKey *keys.KeyPair, certificate []byte) error {
	_, frame, err := conn.ReadMessage()
	if err != nil {
		return err
	}
	var hello waWa6.HandshakeMessage
	if err := proto.Unmarshal(frame[len(socket.WAConnHeader)+socket.FrameLengthSize:], &hello); err != nil {
		return err
	}
	clientKey := [32]byte(hello.GetClientHello().GetEphemeral())
	ephemeral := keys.NewKeyPair()

	noise := socket.NewNoiseHandshake()
	noise.Start(socket.NoiseStartPattern, socket.WAConnHeader)
	noise.Authenticate(clientKey[:])
	noise.Authenticate(ephemeral.Pub[:])
	if err := noise.MixSharedSecretIntoKey(*ephemeral.Priv, clientKey); err != nil {
		return err
	}
	static := noise.Encrypt(serverKey.Pub[:])
	if err := noise.MixSharedSecretIntoKey(*serverKey.Priv, clientKey); err != nil {
		return err
	}
	reply, err := proto.Marshal(&waWa6.HandshakeMessage{ServerHello: &waWa6.HandshakeMessage_ServerHello{
		Ephemeral: ephemeral.Pub[:],
		Static:    static,
		Payload:   noise.Encrypt(certificate),
	}})
	if err != nil {
		return err
	}
	length := []byte{byte(len(reply) >> 16), byte(len(reply) >> 8), byte(len(reply))}
	return conn.WriteMessage(websocket.BinaryMessage, append(length, reply...))
}

// trustedCertificate issues a chain for serverKey and makes whatsmeow trust its root until the
// test ends.
func trustedCertificate(t *testing.T, serverKey *keys.KeyPair) []byte {
	t.Helper()
	marshal := func(message proto.Message) []byte {
		raw, err := proto.Marshal(message)
		if err != nil {
			t.Fatalf("marshal certificate: %v", err)
		}
		return raw
	}
	expiry := proto.Uint64(uint64(time.Now().Add(time.Hour).Unix()))
	issue := func(issuer, subject *keys.KeyPair, issuerSerial, serial uint32) *waCert.CertChain_NoiseCertificate {
		details := marshal(&waCert.CertChain_NoiseCertificate_Details{
			Serial:       proto.Uint32(serial),
			IssuerSerial: proto.Uint32(issuerSerial),
			Key:          subject.Pub[:],
			NotAfter:     expiry,
		})
		signature := ecc.CalculateSignature(ecc.NewDjbECPrivateKey(*issuer.Priv), details)
		return &waCert.CertChain_NoiseCertificate{Details: details, Signature: signature[:]}
	}

	root, intermediate := keys.NewKeyPair(), keys.NewKeyPair()
	whatsAppRoot := whatsmeow.WACertPubKey
	whatsmeow.WACertPubKey = *root.Pub
	t.Cleanup(func() { whatsmeow.WACertPubKey = whatsAppRoot })
	return marshal(&waCert.CertChain{
		Intermediate: issue(root, intermediate, whatsmeow.WACertIssuerSerial, 1),
		Leaf:         issue(intermediate, serverKey, 1, 2),
	})
}
