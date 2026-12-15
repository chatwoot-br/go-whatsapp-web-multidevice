package whatsapp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// slowPreparationRepo delays the chat lookup that builds an outgoing message's
// payload, standing in for media that is slow to save.
type slowPreparationRepo struct {
	domainChatStorage.IChatStorageRepository
	delay time.Duration
}

func (r slowPreparationRepo) GetChat(string) (*domainChatStorage.Chat, error) {
	time.Sleep(r.delay)
	return nil, nil
}

// A message must still reach its webhook after a slow preparation. Saving one
// 150 MB video took 32.9 seconds at the production processor and memory limits,
// and a 30-second budget then dropped the whole message.
func TestHandleWebhookForwardDeliversAfterSlowPreparation(t *testing.T) {
	originalWebhooks, originalEvents, originalChatwoot := config.WhatsappWebhook, config.WhatsappWebhookEvents, config.ChatwootEnabled
	defer func() {
		config.WhatsappWebhook, config.WhatsappWebhookEvents, config.ChatwootEnabled = originalWebhooks, originalEvents, originalChatwoot
	}()

	// The server lives outside the bubble, whose clock only moves while every
	// goroutine in it is asleep. Keep-alive would hold a connection goroutine open.
	received := make(chan string, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received <- string(body)
	}))
	server.Config.SetKeepAlivesEnabled(false)
	server.Start()
	defer server.Close()
	config.WhatsappWebhook, config.WhatsappWebhookEvents, config.ChatwootEnabled = []string{server.URL}, nil, false

	jid := types.NewJID("15551234567", types.DefaultUserServer)
	evt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: jid, Sender: jid, IsFromMe: true},
			ID:            "slow-preparation",
		},
		Message: &waE2E.Message{Conversation: protoString("still delivered")},
	}
	synctest.Test(t, func(*testing.T) {
		handleWebhookForward(context.Background(), evt, slowPreparationRepo{delay: 32900 * time.Millisecond}, nil)
		// The bubble's clock stops when this function returns. Two minutes
		// cover the preparation and every delivery retry.
		time.Sleep(2 * time.Minute)
	})

	select {
	case body := <-received:
		if !strings.Contains(body, "still delivered") {
			t.Fatalf("webhook body = %s, want the message text", body)
		}
	default:
		t.Fatal("the message never reached its webhook")
	}
}
