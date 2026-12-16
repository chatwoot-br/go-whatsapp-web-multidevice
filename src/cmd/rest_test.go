package cmd

import (
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"github.com/gofiber/fiber/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRestFiberConfigDecodesEncodedChatJID guards the UnescapePath fix.
//
// Chatwoot's history-sync client percent-encodes the chat JID, so
// /chat/:chat_jid/messages is hit as ".../5521995539939%40s.whatsapp.net/messages".
// gowa's chat-storage lookup is an exact string match — if fiber leaves "%40"
// literal, every lookup misses and the handler panics with "chat not found".
// This exercises the real production config so dropping UnescapePath fails here.
func TestRestFiberConfigDecodesEncodedChatJID(t *testing.T) {
	cfg := restFiberConfig(nil)
	assert.True(t, cfg.UnescapePath, "UnescapePath must stay enabled so :chat_jid decodes")

	app := fiber.New(cfg)
	app.Get("/chat/:chat_jid/messages", func(c *fiber.Ctx) error {
		return c.SendString(c.Params("chat_jid"))
	})

	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/chat/5521995539939%40s.whatsapp.net/messages", nil))
	assert.NoError(t, err)

	body, _ := io.ReadAll(resp.Body)
	assert.Equal(t, "5521995539939@s.whatsapp.net", string(body),
		"path param must be percent-decoded before reaching the handler")
}

// staticsWithMediaBeingSaved puts one saved file and one still being saved
// under ./statics. It avoids t.TempDir: the file server keeps served files open
// for a while, and Windows cannot delete an open file, which would fail the test.
// On Windows the folder can therefore stay behind in the temp directory; Fiber's
// static route offers no way to close those files sooner.
func staticsWithMediaBeingSaved(t *testing.T) {
	dir, err := os.MkdirTemp("", "statics")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Chdir(dir)
	require.NoError(t, os.MkdirAll("statics/media", 0o755))
	require.NoError(t, os.WriteFile("statics/media/1752404751-a.mp4", []byte("saved"), 0o600))
	require.NoError(t, os.WriteFile("statics/media/.download-123", []byte("partial"), 0o600))
	require.NoError(t, os.MkdirAll("statics/site", 0o755))
	require.NoError(t, os.WriteFile("statics/site/index.html", []byte("index"), 0o600))
}

func assertStaticsStatus(t *testing.T, app *fiber.App, path string, want int) {
	t.Helper()
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil))
	require.NoError(t, err)
	assert.Equal(t, want, resp.StatusCode, path)
}

// The statics route needs no sign-in, so it must not hand out media that is
// still being saved and verified, however the request spells the path. Saved
// media stays available under any base path, including one with a leading dot.
func TestServeStaticsHidesMediaBeingSaved(t *testing.T) {
	staticsWithMediaBeingSaved(t)

	previous := config.AppBasePath
	defer func() { config.AppBasePath = previous }()
	for _, basePath := range []string{"", "/gowa", "/.gowa/whatsapp-gateway"} {
		config.AppBasePath = basePath
		app := fiber.New(restFiberConfig(nil))
		serveStatics(app)

		for path, want := range map[string]int{
			"/statics/media/1752404751-a.mp4":       fiber.StatusOK,
			"/statics/site/":                        fiber.StatusOK,
			"/statics/media/.download-123":          fiber.StatusNotFound,
			"/statics/media/%2Edownload-123":        fiber.StatusNotFound,
			"/statics/media%2F.download-123":        fiber.StatusNotFound,
			"/statics/x/../media/.download-123":     fiber.StatusNotFound,
			"/statics/../../../media/.download-123": fiber.StatusNotFound,
		} {
			assertStaticsStatus(t, app, basePath+path, want)
		}
	}
}

// Windows opens .download-123 under its short name too, so the route must check
// the name on disk. A symlink stands in for that short name, and another for a
// folder index that leads to it.
func TestServeStaticsHidesMediaBeingSavedUnderAnotherName(t *testing.T) {
	staticsWithMediaBeingSaved(t)
	if err := os.Symlink(".download-123", "statics/media/DOWNLO~1"); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("this account may not create symlinks: %v", err)
		}
		t.Fatal(err)
	}
	require.NoError(t, os.MkdirAll("statics/media/album", 0o755))
	require.NoError(t, os.Symlink(filepath.Join("..", ".download-123"), "statics/media/album/index.html"))
	app := fiber.New(restFiberConfig(nil))
	serveStatics(app)

	assertStaticsStatus(t, app, "/statics/media/DOWNLO~1", fiber.StatusNotFound)
	assertStaticsStatus(t, app, "/statics/media/album/", fiber.StatusNotFound)
}
