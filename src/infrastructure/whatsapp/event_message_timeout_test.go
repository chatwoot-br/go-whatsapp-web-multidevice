package whatsapp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"go.mau.fi/whatsmeow/util/cbcutil"
	"go.mau.fi/whatsmeow/util/hkdfutil"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

// slowMediaHost answers a media download after delay, unless its context ends first.
type slowMediaHost struct {
	delay time.Duration
	body  []byte
}

func (h slowMediaHost) RoundTrip(r *http.Request) (*http.Response, error) {
	select {
	case <-r.Context().Done():
		return nil, r.Context().Err()
	case <-time.After(h.delay):
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(h.body)), Request: r}, nil
	}
}

// encryptedVideoForTest encrypts content as WhatsApp does and returns the
// message describing it with the bytes its media host would send.
func encryptedVideoForTest(t *testing.T, content []byte) (*waE2E.VideoMessage, []byte) {
	t.Helper()
	mediaKey := bytes.Repeat([]byte{7}, 32)
	keys := hkdfutil.SHA256(mediaKey, nil, []byte(whatsmeow.MediaVideo), 112)
	iv, cipherKey, macKey := keys[:16], keys[16:48], keys[48:80]
	contentSum := sha256.Sum256(content)
	encrypted, err := cbcutil.Encrypt(cipherKey, iv, content)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, macKey)
	mac.Write(iv)
	mac.Write(encrypted)
	encrypted = append(encrypted, mac.Sum(nil)[:10]...)
	encryptedSum := sha256.Sum256(encrypted)
	return &waE2E.VideoMessage{
		DirectPath:    proto.String("/v/video"),
		MediaKey:      mediaKey,
		FileSHA256:    contentSum[:],
		FileEncSHA256: encryptedSum[:],
		FileLength:    proto.Uint64(uint64(len(content))),
		Mimetype:      proto.String("video/mp4"),
	}, encrypted
}

// A received video that is slow to save must still reach its webhook. Saving
// one 150 MB video took 32.9 seconds at the production processor and memory
// limits, and a 30-second limit then dropped the whole message.
func TestHandleWebhookForwardDeliversSlowReceivedVideo(t *testing.T) {
	originalWebhooks, originalEvents, originalChatwoot := config.WhatsappWebhook, config.WhatsappWebhookEvents, config.ChatwootEnabled
	originalDownload, originalMedia := config.WhatsappAutoDownloadMedia, config.PathMedia
	defer func() {
		config.WhatsappWebhook, config.WhatsappWebhookEvents, config.ChatwootEnabled = originalWebhooks, originalEvents, originalChatwoot
		config.WhatsappAutoDownloadMedia, config.PathMedia = originalDownload, originalMedia
	}()

	// The server lives outside the bubble, whose clock only moves while every
	// goroutine in it is asleep. Keep-alive would hold a connection goroutine open.
	received := make(chan []byte, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received <- body
	}))
	server.Config.SetKeepAlivesEnabled(false)
	server.Start()
	defer server.Close()
	config.WhatsappWebhook, config.WhatsappWebhookEvents, config.ChatwootEnabled = []string{server.URL}, nil, false
	config.WhatsappAutoDownloadMedia, config.PathMedia = true, t.TempDir()

	video, encrypted := encryptedVideoForTest(t, []byte("video content"))
	jid := types.NewJID("15551234567", types.DefaultUserServer)
	evt := &events.Message{
		Info:    types.MessageInfo{MessageSource: types.MessageSource{Chat: jid, Sender: jid}, ID: "slow-video"},
		Message: &waE2E.Message{VideoMessage: video},
	}
	synctest.Test(t, func(*testing.T) {
		client := whatsmeow.NewClient(&store.Device{}, waLog.Noop)
		client.SetMediaHTTPClient(&http.Client{Transport: slowMediaHost{delay: 32900 * time.Millisecond, body: encrypted}})
		// whatsmeow only learns its media hosts over a logged-in connection.
		hosts := reflect.ValueOf(client).Elem().FieldByName("mediaConnCache")
		reflect.NewAt(hosts.Type(), unsafe.Pointer(hosts.UnsafeAddr())).Elem().Set(reflect.ValueOf(&whatsmeow.MediaConn{
			TTL: 3600, FetchedAt: time.Now(), Hosts: []whatsmeow.MediaConnHost{{Hostname: "media.invalid"}},
		}))

		handleWebhookForward(context.Background(), evt, nil, client)
		// The bubble's clock stops when this function returns. Two minutes
		// cover the download and every delivery retry.
		time.Sleep(2 * time.Minute)
	})

	select {
	case body := <-received:
		var event struct{ Payload struct{ Video string } }
		if err := json.Unmarshal(body, &event); err != nil {
			t.Fatal(err)
		}
		saved, err := os.ReadFile(event.Payload.Video)
		if err != nil || string(saved) != "video content" {
			t.Fatalf("webhook %s names a file holding %q (%v), want the video", body, saved, err)
		}
	default:
		t.Fatal("the message never reached its webhook")
	}
}

// Only saving media needs the longer limit; an unreachable webhook must not
// hold every text, reaction or edit for minutes.
func TestWebhookTimeoutForKeepsTheShortLimitWithoutADownload(t *testing.T) {
	original := config.WhatsappAutoDownloadMedia
	defer func() { config.WhatsappAutoDownloadMedia = original }()

	video := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}}
	for _, tt := range []struct {
		name         string
		autoDownload bool
		message      *waE2E.Message
		want         time.Duration
	}{
		{"text", true, &waE2E.Message{Conversation: proto.String("hi")}, 30 * time.Second},
		{"reaction", true, &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{}}, 30 * time.Second},
		{"edit", true, &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{EditedMessage: video}}, 30 * time.Second},
		{"video with downloads off", false, video, 30 * time.Second},
		{"video", true, video, 5 * time.Minute},
		{"disappearing video", true, &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: video}}, 5 * time.Minute},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config.WhatsappAutoDownloadMedia = tt.autoDownload
			if got := webhookTimeoutFor(tt.message); got != tt.want {
				t.Fatalf("limit = %s, want %s", got, tt.want)
			}
		})
	}
}
