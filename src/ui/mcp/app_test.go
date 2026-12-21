package mcp_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/mcp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/usecase"
	"github.com/mark3labs/mcp-go/server"
	"go.mau.fi/whatsmeow/store/sqlstore"
)

// Intent: an MCP client can pair a number when no device is listed, as after the only number is unlinked
// on the phone. Every other tool needs exactly one device, so asking again must not add a second one.
func TestLoginToolsPairWithoutListedDevice(t *testing.T) {
	for name, call := range map[string]string{
		"QR code":      `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whatsapp_login_qr"}}`,
		"pairing code": `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whatsapp_login_with_code","arguments":{"phone":"6289605618701"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			var dialed []string
			// The refusal ends each login where WhatsApp's own part would begin.
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				dialed = append(dialed, r.Method+" "+r.Host)
				w.WriteHeader(http.StatusBadGateway)
			}))
			defer proxy.Close()
			defer func(previous string) { config.WhatsappProxyURL = previous }(config.WhatsappProxyURL)
			config.WhatsappProxyURL = proxy.URL
			manager, tools := newGateway(t)

			for range 2 {
				tools.HandleMessage(context.Background(), []byte(call))
			}
			proxy.Close()

			const whatsApp = "CONNECT web.whatsapp.com:443"
			if len(dialed) != 2 || dialed[0] != whatsApp || dialed[1] != whatsApp {
				t.Fatalf("two logins dialed %q, want %q twice", dialed, whatsApp)
			}
			if listed := manager.ListDevices(); len(listed) != 1 {
				t.Fatalf("%d devices listed after two logins, want 1", len(listed))
			}
		})
	}
}

func newGateway(t *testing.T) (*whatsapp.DeviceManager, *server.MCPServer) {
	t.Helper()
	dir := t.TempDir()
	open := func(name string) string {
		return sqlite.FormatChatStorageURI("file:"+filepath.Join(dir, name), true, true)
	}
	sessions, err := sqlstore.New(context.Background(), sqlite.DriverName, open("whatsapp.db"), nil)
	if err != nil {
		t.Fatalf("create session store: %v", err)
	}
	t.Cleanup(func() { _ = sessions.Close() })
	db, err := sql.Open(sqlite.DriverName, open("chatstorage.db"))
	if err != nil {
		t.Fatalf("open chat storage: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	chats := chatstorage.NewStorageRepository(db)
	if err := chats.InitializeSchema(); err != nil {
		t.Fatalf("create chat tables: %v", err)
	}
	manager := whatsapp.NewDeviceManager(sessions, nil, chats)
	tools := server.NewMCPServer("gateway", "test")
	mcp.InitMcpApp(usecase.NewAppService(chats, manager)).AddAppTools(tools)
	return manager, tools
}
