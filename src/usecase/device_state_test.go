package usecase

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	"go.mau.fi/whatsmeow/store"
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
// connection it has now, and reading its state waits for neither a redial nor a close.
func TestDeviceStateFollowsConnection(t *testing.T) {
	link := newWhatsAppLink(t)
	client, devices, logins := newPairedDevice(t)
	requireReportedState(t, devices, domainDevice.DeviceStateDisconnected)

	release := link.handshake.hold(t)
	connected := make(chan error, 1)
	go func() { connected <- client.Connect() }()
	receive(t, link.handshake.reached, "the client to start the handshake")
	requireReportedState(t, devices, domainDevice.DeviceStateDisconnected)

	release()
	if err := receive(t, connected, "the client to connect"); err != nil {
		t.Fatalf("connect: %v", err)
	}
	requireReportedState(t, devices, domainDevice.DeviceStateConnected)

	// whatsmeow announces a login only after a few more queries, which newPairedDevice keeps back.
	link.acceptLogin(t)
	firstLogin := receive(t, logins, "the client to see its login accepted")
	requireReportedState(t, devices, domainDevice.DeviceStateLoggedIn)

	release = link.dial.hold(t)
	link.drop(t)
	receive(t, link.dial.reached, "the client to redial after the drop")
	requireReportedState(t, devices, domainDevice.DeviceStateDisconnected)

	release()
	if !client.WaitForConnection(testWait) {
		t.Fatal("the client never reconnected")
	}
	requireReportedState(t, devices, domainDevice.DeviceStateConnected)

	// whatsmeow handles a login in a goroutine of its own, so the dropped connection's can run now.
	client.DangerousInternals().HandleConnectSuccess(firstLogin, &waBinary.Node{Tag: "success"})
	receive(t, logins, "the client to handle the late login")
	requireReportedState(t, devices, domainDevice.DeviceStateConnected)

	link.acceptLogin(t)
	receive(t, logins, "the client to see its second login accepted")
	requireReportedState(t, devices, domainDevice.DeviceStateLoggedIn)

	release = link.close.hold(t)
	closed := make(chan struct{})
	go func() {
		client.Disconnect()
		close(closed)
	}()
	receive(t, link.close.reached, "the client to close the connection")
	requireReportedState(t, devices, domainDevice.DeviceStateDisconnected)
	select {
	case <-closed:
		t.Fatal("reading the state waited for the close to end")
	default:
	}
	release()
	receive(t, closed, "the client to disconnect")
}

// Intent: is_logged_in in the status answer keeps meaning that the session was authenticated,
// which callers read together with is_connected.
func TestGetStatusKeepsLoginFlagAfterDrop(t *testing.T) {
	link := newWhatsAppLink(t)
	client, devices, logins := newPairedDevice(t)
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
	link.acceptLogin(t)
	receive(t, logins, "the client to see its login accepted")
	link.drop(t)
	receive(t, dropped, "the client to notice the drop")

	connected, loggedIn, err := devices.GetStatus(context.Background(), testDeviceID)
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if connected || !loggedIn {
		t.Fatalf("GetStatus = connected %t, logged in %t; want false, true", connected, loggedIn)
	}
}

func receive[T any](t *testing.T, from <-chan T, what string) T {
	t.Helper()
	select {
	case value := <-from:
		return value
	case <-time.After(testWait):
		t.Fatalf("waited too long for %s", what)
		panic("unreachable")
	}
}

// newPairedDevice stores a paired session and lets the device manager build its client, as the
// gateway does when it starts. Each login WhatsApp accepts arrives in logins.
func newPairedDevice(t *testing.T) (client *whatsmeow.Client, devices domainDevice.IDeviceUsecase, logins <-chan context.Context) {
	t.Helper()
	client, manager, logins := newPairedManager(t)
	return client, NewDeviceService(manager), logins
}

func newPairedManager(t *testing.T) (client *whatsmeow.Client, manager *whatsapp.DeviceManager, logins <-chan context.Context) {
	t.Helper()
	_, container := newSavedSession(t)
	manager = whatsapp.NewDeviceManager(container, nil, nil)
	instance, err := manager.EnsureClient(context.Background(), testDeviceID)
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	client = instance.GetClient()
	t.Cleanup(client.Disconnect)
	accepted := make(chan context.Context, 1)
	client.Store.PreKeys = stopAfterLogin{client.Store.PreKeys, accepted}
	return client, manager, accepted
}

// newSavedSession returns the database with a paired session, and whatsmeow's store on top of it.
func newSavedSession(t *testing.T) (*sql.DB, *sqlstore.Container) {
	t.Helper()
	ctx := context.Background()
	uri := sqlite.FormatChatStorageURI("file:"+filepath.Join(t.TempDir(), "whatsmeow.db"), true, true)
	db, err := sql.Open(sqlite.DriverName, uri)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	container := sqlstore.NewWithDB(db, sqlite.DriverName, nil)
	t.Cleanup(func() { _ = container.Close() })
	if err := container.Upgrade(ctx); err != nil {
		t.Fatalf("create sqlstore: %v", err)
	}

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
	return db, container
}

// stopAfterLogin passes on the context of every accepted login, which is tied to the connection it
// came on. After recording a login, whatsmeow starts a goroutine that counts the prekeys, makes
// its queries and only then sends the Connected event, so ending it here keeps back the rest.
type stopAfterLogin struct {
	store.PreKeyStore
	accepted chan<- context.Context
}

func (s stopAfterLogin) UploadedPreKeyCount(ctx context.Context) (int, error) {
	s.accepted <- ctx
	runtime.Goexit()
	return 0, nil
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

// whatsAppLink is the network between the gateway and a local server that stands in for
// WhatsApp, so a test can cut the connection and hold it at each step.
type whatsAppLink struct {
	server                 string
	dial, handshake, close checkpoint
	sessions               chan func(waBinary.Node) error
	refusals               atomic.Int32 // how many of the next connections get HTTP 503, as in an outage
	// answer replies to a client's request. Without a reply, the client keeps waiting.
	answer func(request *waBinary.Node) (reply waBinary.Node, ok bool)
	// abandoned receives each connection that the client ends before logging in. Without it, one fails the test.
	abandoned chan error

	mu   sync.Mutex
	conn net.Conn
}

func newWhatsAppLink(t *testing.T) *whatsAppLink {
	t.Helper()
	serverKey := keys.NewKeyPair()
	certificate := trustedCertificate(t, serverKey)
	link := &whatsAppLink{
		dial:      checkpoint{reached: make(chan struct{}, 1)},
		handshake: checkpoint{reached: make(chan struct{}, 1)},
		close:     checkpoint{reached: make(chan struct{}, 1)},
		sessions:  make(chan func(waBinary.Node) error, 1),
	}

	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	app.Use(func(c *fiber.Ctx) error {
		if link.refusals.Add(-1) >= 0 {
			return c.SendStatus(http.StatusServiceUnavailable)
		}
		return c.Next()
	})
	app.Get("/ws/chat", websocket.New(func(conn *websocket.Conn) {
		conn.SetCloseHandler(func(int, string) error {
			link.close.pass()
			return nil
		})
		send, open, err := link.answerHandshake(conn, serverKey, certificate)
		if err != nil {
			if link.abandoned != nil {
				link.abandoned <- err
				return
			}
			t.Errorf("stand-in handshake: %v", err)
			return
		}
		link.sessions <- send
		for {
			_, message, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if link.answer == nil {
				continue
			}
			request, err := open(message)
			if err != nil {
				t.Errorf("stand-in read: %v", err)
				return
			}
			if reply, ok := link.answer(request); ok {
				if err := send(reply); err != nil {
					t.Errorf("stand-in answer: %v", err)
					return
				}
			}
		}
	}))
	issuer := httptest.NewTLSServer(http.NotFoundHandler())
	issuer.Close()
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: issuer.TLS.Certificates})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	link.server = listener.Addr().String()
	go func() { _ = app.Listener(listener) }()
	t.Cleanup(func() { _ = app.Shutdown() })

	// whatsmeow builds its clients' transports from this one.
	transport := http.DefaultTransport
	http.DefaultTransport = &http.Transport{
		DialContext:     link.dialServer,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	t.Cleanup(func() { http.DefaultTransport = transport })
	return link
}

func (l *whatsAppLink) dialServer(ctx context.Context, network, _ string) (net.Conn, error) {
	l.dial.pass()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, l.server)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.conn = conn
	return conn, nil
}

func (l *whatsAppLink) drop(t *testing.T) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.conn.Close(); err != nil {
		t.Fatalf("drop: %v", err)
	}
}

// acceptLogin sends the <success> stanza with which WhatsApp accepts the session. The function it
// returns sends more stanzas on that connection.
func (l *whatsAppLink) acceptLogin(t *testing.T) (send func(waBinary.Node) error) {
	t.Helper()
	send = receive(t, l.sessions, "the server to finish the handshake")
	if err := send(waBinary.Node{Tag: "success"}); err != nil {
		t.Fatalf("accept login: %v", err)
	}
	return send
}

// checkpoint stops whoever passes it from hold until release.
type checkpoint struct {
	reached chan struct{}

	mu   sync.Mutex
	gate chan struct{}
}

// hold also releases when the test ends: a client cannot disconnect while it is held.
func (c *checkpoint) hold(t *testing.T) (release func()) {
	gate := make(chan struct{})
	c.mu.Lock()
	c.gate = gate
	c.mu.Unlock()
	release = sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.gate = nil
		close(gate)
	})
	t.Cleanup(release)
	return release
}

func (c *checkpoint) pass() {
	c.mu.Lock()
	gate := c.gate
	c.mu.Unlock()
	if gate == nil {
		return
	}
	select {
	case c.reached <- struct{}{}:
	default:
	}
	<-gate
}

// answerHandshake is the server's half of the Noise XX handshake in whatsmeow's doHandshake. It
// returns a function that sends a stanza to the client and one that opens a message from it.
func (l *whatsAppLink) answerHandshake(conn *websocket.Conn, serverKey *keys.KeyPair, certificate []byte) (send func(waBinary.Node) error, open func([]byte) (*waBinary.Node, error), err error) {
	read := func(header int) (*waWa6.HandshakeMessage, error) {
		_, frame, err := conn.ReadMessage()
		if err != nil {
			return nil, err
		}
		var message waWa6.HandshakeMessage
		return &message, proto.Unmarshal(frame[header+socket.FrameLengthSize:], &message)
	}
	write := func(data []byte) error {
		length := []byte{byte(len(data) >> 16), byte(len(data) >> 8), byte(len(data))}
		return conn.WriteMessage(websocket.BinaryMessage, append(length, data...))
	}

	hello, err := read(len(socket.WAConnHeader))
	if err != nil {
		return nil, nil, err
	}
	l.handshake.pass()

	clientKey := [32]byte(hello.GetClientHello().GetEphemeral())
	ephemeral := keys.NewKeyPair()
	noise := socket.NewNoiseHandshake()
	noise.Start(socket.NoiseStartPattern, socket.WAConnHeader)
	noise.Authenticate(clientKey[:])
	noise.Authenticate(ephemeral.Pub[:])
	// NoiseHandshake keeps the chaining key, which the transport keys come from, to itself.
	chainingKey := []byte(socket.NoiseStartPattern)
	mix := func(private, public [32]byte) error {
		secret, err := sharedSecret(private, public)
		if err != nil {
			return err
		}
		chainingKey, _, err = splitKey(secret, chainingKey)
		return errors.Join(err, noise.MixIntoKey(secret))
	}
	if err := mix(*ephemeral.Priv, clientKey); err != nil {
		return nil, nil, err
	}
	static := noise.Encrypt(serverKey.Pub[:])
	if err := mix(*serverKey.Priv, clientKey); err != nil {
		return nil, nil, err
	}
	reply, err := proto.Marshal(&waWa6.HandshakeMessage{ServerHello: &waWa6.HandshakeMessage_ServerHello{
		Ephemeral: ephemeral.Pub[:],
		Static:    static,
		Payload:   noise.Encrypt(certificate),
	}})
	if err != nil {
		return nil, nil, err
	}
	if err := write(reply); err != nil {
		return nil, nil, err
	}

	finish, err := read(0)
	if err != nil {
		return nil, nil, err
	}
	clientStatic, err := noise.Decrypt(finish.GetClientFinish().GetStatic())
	if err != nil {
		return nil, nil, err
	}
	if err := mix(*ephemeral.Priv, [32]byte(clientStatic)); err != nil {
		return nil, nil, err
	}
	fromClient, toClient, err := splitKey(nil, chainingKey)
	if err != nil {
		return nil, nil, err
	}
	outgoing, err := newStanzaCipher(toClient)
	if err != nil {
		return nil, nil, err
	}
	incoming, err := newStanzaCipher(fromClient)
	if err != nil {
		return nil, nil, err
	}
	send = func(node waBinary.Node) error {
		stanza, err := waBinary.Marshal(node)
		if err != nil {
			return err
		}
		outgoing.mu.Lock()
		defer outgoing.mu.Unlock()
		return write(outgoing.Seal(nil, outgoing.nextNonce(), stanza, nil))
	}
	open = func(message []byte) (*waBinary.Node, error) {
		stanza, err := incoming.Open(nil, incoming.nextNonce(), message[socket.FrameLengthSize:], nil)
		if err != nil {
			return nil, err
		}
		if stanza, err = waBinary.Unpack(stanza); err != nil {
			return nil, err
		}
		return waBinary.Unmarshal(stanza)
	}
	return send, open, nil
}

// stanzaCipher is one direction of a connection. Its nonce counts the stanzas, so the lock also keeps
// them in that order on the wire.
type stanzaCipher struct {
	cipher.AEAD
	mu      sync.Mutex
	stanzas uint32
}

func newStanzaCipher(key []byte) (*stanzaCipher, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	return &stanzaCipher{AEAD: aead}, err
}

func (c *stanzaCipher) nextNonce() []byte {
	nonce := make([]byte, c.NonceSize())
	binary.BigEndian.PutUint32(nonce[c.NonceSize()-4:], c.stanzas)
	c.stanzas++
	return nonce
}

func sharedSecret(private, public [32]byte) ([]byte, error) {
	own, err := ecdh.X25519().NewPrivateKey(private[:])
	if err != nil {
		return nil, err
	}
	peer, err := ecdh.X25519().NewPublicKey(public[:])
	if err != nil {
		return nil, err
	}
	return own.ECDH(peer)
}

func splitKey(secret, salt []byte) (first, second []byte, err error) {
	key, err := hkdf.Key(sha256.New, secret, salt, "", 64)
	if err != nil {
		return nil, nil, err
	}
	return key[:32], key[32:], nil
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
