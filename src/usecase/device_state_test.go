package usecase

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/websocket/v2"
	"go.mau.fi/libsignal/ecc"
	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/proto/waCert"
	"go.mau.fi/whatsmeow/proto/waWa6"
	"go.mau.fi/whatsmeow/socket"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"go.mau.fi/whatsmeow/util/keys"
	"google.golang.org/protobuf/proto"
)

const (
	testDeviceID = "6289605618749:1@s.whatsapp.net"
	// testWait only bounds a failing run: every wait below ends on an event.
	testWait = 10 * time.Second
)

// Intent: a device is reported as logged_in only while WhatsApp has accepted its session on the
// connection it has now, and reading its state does not wait for the redial.
func TestDeviceStateFollowsConnection(t *testing.T) {
	routes := map[string]func(*testing.T, *whatsAppLink){
		"direct":        func(*testing.T, *whatsAppLink) {},
		"through proxy": useProxy,
	}
	for name, route := range routes {
		t.Run(name, func(t *testing.T) {
			link := newWhatsAppLink(t)
			route(t, link)
			client, devices := newPairedDevice(t)
			requireReportedState(t, devices, domainDevice.DeviceStateDisconnected)

			if err := client.Connect(); err != nil {
				t.Fatalf("connect: %v", err)
			}
			requireReportedState(t, devices, domainDevice.DeviceStateConnected)
			confirmLogin(t, client)
			requireReportedState(t, devices, domainDevice.DeviceStateLoggedIn)

			release := link.stallDials(t)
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
			requireReportedState(t, devices, domainDevice.DeviceStateConnected)

			// whatsmeow announces a login after a few more queries, so the one of the dropped
			// connection can arrive now.
			client.DangerousInternals().DispatchEvent(&events.Connected{})
			requireReportedState(t, devices, domainDevice.DeviceStateConnected)

			confirmLogin(t, client)
			requireReportedState(t, devices, domainDevice.DeviceStateLoggedIn)
		})
	}
}

// Intent: is_logged_in in the status answer keeps meaning that the session was authenticated,
// which callers read together with is_connected.
func TestGetStatusKeepsLoginFlagAfterDrop(t *testing.T) {
	link := newWhatsAppLink(t)
	client, devices := newPairedDevice(t)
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
	confirmLogin(t, client)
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

// newPairedDevice stores a paired session and lets the device manager build its client, as the
// gateway does when it starts.
func newPairedDevice(t *testing.T) (*whatsmeow.Client, domainDevice.IDeviceUsecase) {
	t.Helper()
	ctx := context.Background()
	uri := sqlite.FormatChatStorageURI("file:"+filepath.Join(t.TempDir(), "whatsmeow.db"), true, true)
	container, err := sqlstore.New(ctx, sqlite.DriverName, uri, nil)
	if err != nil {
		t.Fatalf("create sqlstore: %v", err)
	}
	t.Cleanup(func() { _ = container.Close() })

	jid, err := types.ParseJID(testDeviceID)
	if err != nil {
		t.Fatalf("parse JID: %v", err)
	}
	session := container.NewDevice()
	session.ID = &jid
	session.Account = &waAdv.ADVSignedDeviceIdentity{
		Details:             []byte{1},
		AccountSignature:    make([]byte, 64),
		AccountSignatureKey: make([]byte, 32),
		DeviceSignature:     make([]byte, 64),
	}
	if err := session.Save(ctx); err != nil {
		t.Fatalf("save session: %v", err)
	}

	manager := whatsapp.NewDeviceManager(container, nil, nil)
	instance, err := manager.EnsureClient(ctx, testDeviceID)
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	client := instance.GetClient()
	t.Cleanup(client.Disconnect)
	return client, NewDeviceService(manager)
}

// confirmLogin hands the client the <success> stanza WhatsApp sends once it accepts a session,
// and returns when the client has announced it. The context is over because the client first
// makes queries the local server never answers.
func confirmLogin(t *testing.T, client *whatsmeow.Client) {
	t.Helper()
	announced := make(chan struct{})
	id := client.AddEventHandler(func(evt any) {
		if _, ok := evt.(*events.Connected); ok {
			close(announced)
		}
	})
	defer client.RemoveEventHandler(id)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client.DangerousInternals().HandleConnectSuccess(ctx, &waBinary.Node{Tag: "success"})
	select {
	case <-announced:
	case <-time.After(testWait):
		t.Fatal("the client never announced the login")
	}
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

// whatsAppLink is the network between the gateway and a local server that answers WhatsApp's
// handshake, so a test can cut the connection and stall the redial.
type whatsAppLink struct {
	server  string
	proxy   string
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
	issuer := httptest.NewTLSServer(http.NotFoundHandler())
	issuer.Close()
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: issuer.TLS.Certificates})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = app.Listener(listener) }()
	t.Cleanup(func() { _ = app.Shutdown() })

	link := &whatsAppLink{server: listener.Addr().String(), stalled: make(chan struct{}, 1)}
	// whatsmeow builds its clients' transports from this one.
	transport := http.DefaultTransport
	http.DefaultTransport = &http.Transport{
		DialContext:     link.dial,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	t.Cleanup(func() { http.DefaultTransport = transport })
	return link
}

// useProxy sends the gateway through an HTTP proxy that only reaches the local server, and
// makes every dial around that proxy fail.
func useProxy(t *testing.T, link *whatsAppLink) {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "web.whatsapp.com:443" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		server, err := net.Dial("tcp", link.server)
		if err != nil {
			t.Errorf("proxy: %v", err)
			return
		}
		defer server.Close()
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("proxy: %v", err)
			return
		}
		defer client.Close()
		_, _ = io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() {
			_, _ = io.Copy(server, client)
			_ = server.Close()
		}()
		_, _ = io.Copy(client, server)
	}))
	t.Cleanup(proxy.Close)
	link.proxy = proxy.Listener.Addr().String()

	proxyURL := config.WhatsappProxyURL
	config.WhatsappProxyURL = proxy.URL
	t.Cleanup(func() { config.WhatsappProxyURL = proxyURL })
}

func (l *whatsAppLink) dial(ctx context.Context, network, address string) (net.Conn, error) {
	switch {
	case l.proxy == "":
		address = l.server
	case address != l.proxy:
		return nil, fmt.Errorf("dial to %s went around the proxy", address)
	}

	l.mu.Lock()
	gate := l.gate
	l.mu.Unlock()
	if gate != nil {
		select {
		case l.stalled <- struct{}{}:
		default:
		}
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.conn = conn
	return conn, nil
}

// stallDials holds every new dial until release, which the test's cleanup also calls: a client
// cannot disconnect while its dial is stalled.
func (l *whatsAppLink) stallDials(t *testing.T) (release func()) {
	gate := make(chan struct{})
	l.mu.Lock()
	l.gate = gate
	l.mu.Unlock()
	release = sync.OnceFunc(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.gate = nil
		close(gate)
	})
	t.Cleanup(release)
	return release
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
