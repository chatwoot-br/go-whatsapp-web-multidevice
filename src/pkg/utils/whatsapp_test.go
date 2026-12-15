package utils

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// TestGetMessageDigestOrSignature_KnownVector verifies HMAC-SHA256 with a
// fixed key/body pair against the value an independent reference computation
// produces, locking the cipher choice (HMAC-SHA256, hex-encoded) against
// future regressions. The webhook contract documents
// `X-Hub-Signature-256: sha256=<hex>` so the encoding must remain hex.
func TestGetMessageDigestOrSignature_KnownVector(t *testing.T) {
	body := []byte(`{"event":"history_sync_complete","device_id":"x","payload":{}}`)
	key := []byte("secret-shared-with-webhook-receiver")

	// Reference: compute HMAC-SHA256 the canonical way and compare.
	mac := hmac.New(sha256.New, key)
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))

	got, err := GetMessageDigestOrSignature(body, key)
	if err != nil {
		t.Fatalf("GetMessageDigestOrSignature: %v", err)
	}
	if got != expected {
		t.Fatalf("got %s, want %s (HMAC-SHA256 mismatch)", got, expected)
	}
	// Sanity: hex output is 64 chars (SHA256 = 32 bytes).
	if len(got) != 64 {
		t.Fatalf("HMAC-SHA256 hex must be 64 chars, got %d", len(got))
	}
}

// TestGetMessageDigestOrSignature_NotPlainSHA256 guards against an accidental
// downgrade from HMAC-SHA256 to plain SHA256 — the two produce different
// outputs for the same body+key. The webhook receivers verify by HMAC, so a
// downgrade would silently break every consumer.
func TestGetMessageDigestOrSignature_NotPlainSHA256(t *testing.T) {
	body := []byte("payload")
	key := []byte("k")

	hmacOut, err := GetMessageDigestOrSignature(body, key)
	if err != nil {
		t.Fatalf("GetMessageDigestOrSignature: %v", err)
	}
	plain := sha256.Sum256(body)
	plainHex := hex.EncodeToString(plain[:])
	if hmacOut == plainHex {
		t.Fatalf("function is plain SHA256, not HMAC: %s", hmacOut)
	}
}

// TestGetMessageDigestOrSignature_KeySensitive ensures changing the key changes
// the output — guards against the function ignoring the secret entirely.
func TestGetMessageDigestOrSignature_KeySensitive(t *testing.T) {
	body := []byte("payload")
	a, err := GetMessageDigestOrSignature(body, []byte("k1"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := GetMessageDigestOrSignature(body, []byte("k2"))
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("different keys must produce different signatures (a=%s, b=%s)", a, b)
	}
}

func TestDetermineMediaExtension(t *testing.T) {
	tests := []struct {
		name       string
		filename   string
		mimeType   string
		wantSuffix string
	}{
		{
			name:       "DocxFromFilename",
			filename:   "report.docx",
			mimeType:   "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
			wantSuffix: ".docx",
		},
		{
			name:       "XlsxFromMime",
			filename:   "",
			mimeType:   "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
			wantSuffix: ".xlsx",
		},
		{
			name:       "PptxFromMime",
			filename:   "",
			mimeType:   "application/vnd.openxmlformats-officedocument.presentationml.presentation",
			wantSuffix: ".pptx",
		},
		{
			name:       "ZipFallback",
			filename:   "",
			mimeType:   "application/zip",
			wantSuffix: ".zip",
		},
		{
			name:       "AudioOgaWithCodecsParam",
			filename:   "",
			mimeType:   "audio/ogg; codecs=opus",
			wantSuffix: ".oga",
		},
		{
			name:       "ExeFromFilename",
			filename:   "installer.exe",
			mimeType:   "application/octet-stream",
			wantSuffix: ".exe",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := determineMediaExtension(tt.filename, tt.mimeType)
			if got != tt.wantSuffix {
				t.Fatalf("determineMediaExtension() = %q, want %q", got, tt.wantSuffix)
			}
		})
	}
}

func TestExtractPhoneFromVCard(t *testing.T) {
	tests := []struct {
		name  string
		vcard string
		want  string
	}{
		{
			name:  "LFEndings",
			vcard: "BEGIN:VCARD\nVERSION:3.0\nFN:Alice\nTEL;type=Mobile:+62 812 3456 7890\nEND:VCARD",
			want:  "+62 812 3456 7890",
		},
		{
			name:  "CRLFEndings",
			vcard: "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Bob\r\nTEL:+1 555 0100\r\nEND:VCARD",
			want:  "+1 555 0100",
		},
		{
			name:  "FoldedLine",
			vcard: "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Julio\r\nTEL;type=CELL;waid=5511998913283:\r\n +5511998913283\r\nEND:VCARD",
			want:  "+5511998913283",
		},
		{
			name:  "NoTelLine",
			vcard: "BEGIN:VCARD\nVERSION:3.0\nFN:Carol\nEND:VCARD",
			want:  "",
		},
		{
			name:  "Empty",
			vcard: "",
			want:  "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractPhoneFromVCard(tt.vcard)
			if got != tt.want {
				t.Fatalf("ExtractPhoneFromVCard() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFormatContactSummary(t *testing.T) {
	tests := []struct {
		name   string
		dName  string
		phone  string
		plural bool
		want   string
	}{
		{name: "SingleNameAndPhone", dName: "Alice", phone: "+62 812", plural: false, want: "Contact: Alice (+62 812)"},
		{name: "SingleNameOnly", dName: "Alice", phone: "", plural: false, want: "Contact: Alice"},
		{name: "SinglePhoneOnly", dName: "", phone: "+62 812", plural: false, want: "Contact: +62 812"},
		{name: "SingleEmpty", dName: "", phone: "", plural: false, want: "Contact shared"},
		{name: "SingleWhitespaceOnly", dName: " ", phone: " ", plural: false, want: "Contact shared"},
		{name: "PluralNameAndPhone", dName: "Alice", phone: "+62 812", plural: true, want: "Contacts: Alice (+62 812)"},
		{name: "PluralEmpty", dName: "", phone: "", plural: true, want: "Contacts shared"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FormatContactSummary(tt.dName, tt.phone, tt.plural)
			if got != tt.want {
				t.Fatalf("FormatContactSummary() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExtractMessageTextFromProtoContactMessage(t *testing.T) {
	phoneVCard := "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Alice\r\nTEL;type=Mobile:\r\n +62 812 3456 7890\r\nEND:VCARD"

	tests := []struct {
		name string
		msg  *waE2E.Message
		want string
	}{
		{
			name: "NameAndPhone",
			msg: &waE2E.Message{
				ContactMessage: &waE2E.ContactMessage{
					DisplayName: strPtr("Alice"),
					Vcard:       strPtr(phoneVCard),
				},
			},
			want: "Contact: Alice (+62 812 3456 7890)",
		},
		{
			name: "NameOnly",
			msg: &waE2E.Message{
				ContactMessage: &waE2E.ContactMessage{
					DisplayName: strPtr("Alice"),
					Vcard:       strPtr(""),
				},
			},
			want: "Contact: Alice",
		},
		{
			name: "PhoneOnly",
			msg: &waE2E.Message{
				ContactMessage: &waE2E.ContactMessage{
					DisplayName: strPtr(""),
					Vcard:       strPtr(phoneVCard),
				},
			},
			want: "Contact: +62 812 3456 7890",
		},
		{
			name: "Neither",
			msg: &waE2E.Message{
				ContactMessage: &waE2E.ContactMessage{
					DisplayName: strPtr(""),
					Vcard:       strPtr(""),
				},
			},
			want: "Contact shared",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractMessageTextFromProto(tt.msg)
			if got != tt.want {
				t.Fatalf("ExtractMessageTextFromProto() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExtractMessageTextFromProtoContactsArrayMessage(t *testing.T) {
	bob := "Bob"
	bobVcard := "BEGIN:VCARD\nVERSION:3.0\nFN:Bob\nTEL:+1 555 0100\nEND:VCARD"
	carol := "Carol"
	carolVcard := "BEGIN:VCARD\nVERSION:3.0\nFN:Carol\nTEL:+1 555 0200\nEND:VCARD"

	tests := []struct {
		name string
		msg  *waE2E.Message
		want string
	}{
		{
			name: "FirstContactWithNameAndPhone",
			msg: &waE2E.Message{
				ContactsArrayMessage: &waE2E.ContactsArrayMessage{
					Contacts: []*waE2E.ContactMessage{
						{DisplayName: &bob, Vcard: &bobVcard},
						{DisplayName: &carol, Vcard: &carolVcard},
					},
				},
			},
			want: "Contacts: Bob (+1 555 0100)",
		},
		{
			name: "EmptyContactsArray",
			msg: &waE2E.Message{
				ContactsArrayMessage: &waE2E.ContactsArrayMessage{Contacts: nil},
			},
			want: "Contacts shared",
		},
		{
			name: "FirstContactEmpty",
			msg: &waE2E.Message{
				ContactsArrayMessage: &waE2E.ContactsArrayMessage{
					Contacts: []*waE2E.ContactMessage{{}},
				},
			},
			want: "Contacts shared",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractMessageTextFromProto(tt.msg)
			if got != tt.want {
				t.Fatalf("ExtractMessageTextFromProto() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExtractMediaInfoIncludesDirectPath(t *testing.T) {
	mediaKey := []byte("media-key")
	fileSHA256 := []byte("file-sha")
	fileEncSHA256 := []byte("file-enc-sha")
	fileLength := uint64(1234)
	mediaURL := "https://mmg.whatsapp.net/v/t62.7118-24/media.enc?ccb=11-4"
	directPath := "/v/t62.7118-24/media.enc?ccb=11-4"

	tests := []struct {
		name     string
		msg      *waE2E.Message
		wantType string
	}{
		{
			name: "Image",
			msg: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
				URL:           proto.String(mediaURL),
				DirectPath:    proto.String(directPath),
				MediaKey:      mediaKey,
				FileSHA256:    fileSHA256,
				FileEncSHA256: fileEncSHA256,
				FileLength:    proto.Uint64(fileLength),
			}},
			wantType: "image",
		},
		{
			name: "Video",
			msg: &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
				URL:           proto.String(mediaURL),
				DirectPath:    proto.String(directPath),
				MediaKey:      mediaKey,
				FileSHA256:    fileSHA256,
				FileEncSHA256: fileEncSHA256,
				FileLength:    proto.Uint64(fileLength),
			}},
			wantType: "video",
		},
		{
			name: "VideoNote",
			msg: &waE2E.Message{PtvMessage: &waE2E.VideoMessage{
				URL:           proto.String(mediaURL),
				DirectPath:    proto.String(directPath),
				MediaKey:      mediaKey,
				FileSHA256:    fileSHA256,
				FileEncSHA256: fileEncSHA256,
				FileLength:    proto.Uint64(fileLength),
			}},
			wantType: "video_note",
		},
		{
			name: "Audio",
			msg: &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
				URL:           proto.String(mediaURL),
				DirectPath:    proto.String(directPath),
				MediaKey:      mediaKey,
				FileSHA256:    fileSHA256,
				FileEncSHA256: fileEncSHA256,
				FileLength:    proto.Uint64(fileLength),
			}},
			wantType: "audio",
		},
		{
			name: "Document",
			msg: &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
				URL:           proto.String(mediaURL),
				DirectPath:    proto.String(directPath),
				MediaKey:      mediaKey,
				FileSHA256:    fileSHA256,
				FileEncSHA256: fileEncSHA256,
				FileLength:    proto.Uint64(fileLength),
				FileName:      proto.String("report.pdf"),
			}},
			wantType: "document",
		},
		{
			name: "Sticker",
			msg: &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
				URL:           proto.String(mediaURL),
				DirectPath:    proto.String(directPath),
				MediaKey:      mediaKey,
				FileSHA256:    fileSHA256,
				FileEncSHA256: fileEncSHA256,
				FileLength:    proto.Uint64(fileLength),
			}},
			wantType: "sticker",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotType, _, gotURL, gotDirectPath, gotMediaKey, gotFileSHA256, gotFileEncSHA256, gotFileLength := ExtractMediaInfo(tt.msg)
			if gotType != tt.wantType {
				t.Fatalf("mediaType = %q, want %q", gotType, tt.wantType)
			}
			if gotURL != mediaURL {
				t.Fatalf("url = %q, want %q", gotURL, mediaURL)
			}
			if gotDirectPath != directPath {
				t.Fatalf("directPath = %q, want %q", gotDirectPath, directPath)
			}
			if !bytes.Equal(gotMediaKey, mediaKey) {
				t.Fatalf("mediaKey = %q, want %q", gotMediaKey, mediaKey)
			}
			if !bytes.Equal(gotFileSHA256, fileSHA256) {
				t.Fatalf("fileSHA256 = %q, want %q", gotFileSHA256, fileSHA256)
			}
			if !bytes.Equal(gotFileEncSHA256, fileEncSHA256) {
				t.Fatalf("fileEncSHA256 = %q, want %q", gotFileEncSHA256, fileEncSHA256)
			}
			if gotFileLength != fileLength {
				t.Fatalf("fileLength = %d, want %d", gotFileLength, fileLength)
			}
		})
	}
}

// A document announced above the cap is refused before any download, so it is
// never fetched just to be rejected, and nothing is left on disk (upstream #874).
func TestExtractMediaRefusesAnnouncedOversizeBeforeDownload(t *testing.T) {
	dir := t.TempDir()
	doc := &waE2E.DocumentMessage{FileLength: proto.Uint64(2 << 30), DirectPath: proto.String("/v/doc")}

	// A nil client would fail any download with ErrClientIsNil.
	_, err := ExtractMedia(context.Background(), nil, dir, doc)
	if err == nil || !strings.Contains(err.Error(), "exceeds the maximum limit") {
		t.Fatalf("ExtractMedia error = %v, want the size limit error", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("storage dir has %d entries, want none", len(entries))
	}
}

// A failed download must not leave its temp file behind (upstream #874).
func TestExtractMediaRemovesTempFileOnDownloadFailure(t *testing.T) {
	dir := t.TempDir()
	doc := &waE2E.DocumentMessage{FileLength: proto.Uint64(10), DirectPath: proto.String("/v/doc")}

	_, err := ExtractMedia(context.Background(), nil, dir, doc)
	if !errors.Is(err, whatsmeow.ErrClientIsNil) {
		t.Fatalf("ExtractMedia error = %v, want ErrClientIsNil", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("storage dir has %d entries, want none", len(entries))
	}
}

// whatsmeow retries a download, on the same host or the next one, by copying
// into the same file again. A partial first attempt must not stay in front of
// the second attempt's bytes (upstream #874).
func TestDownloadFileStartsEachAttemptEmpty(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "download")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	f := downloadFile{File: file, ctx: context.Background(), maxSize: 1 << 20}

	// The same io.Copy shape as whatsmeow: a TeeReader source, so the copy
	// goes through the destination's ReadFrom.
	for _, attempt := range []string{"partial bytes from the first host", "second"} {
		if _, err := io.Copy(f, io.TeeReader(strings.NewReader(attempt), io.Discard)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "second" {
		t.Fatalf("file = %q, want only the last attempt %q", got, "second")
	}
}

// Media that announces no size, or a false one, must stop at the cap while it
// downloads instead of filling the volume, and must not be fetched again from
// the next host.
func TestDownloadFileStopsAtTheCapWhileDownloading(t *testing.T) {
	for _, tt := range []struct {
		name     string
		size     int
		wantSize int64
		wantErr  bool
	}{
		// A 1000-byte file travels as 1008 bytes padded plus a 10-byte MAC.
		{name: "file at the cap", size: 1018, wantSize: 1018},
		{name: "far over the cap", size: 1 << 20, wantSize: 1027, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), "download")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)

			// whatsmeow copies through a TeeReader, which makes io.Copy use ReadFrom.
			body := io.TeeReader(bytes.NewReader(make([]byte, tt.size)), io.Discard)
			_, err = io.Copy(downloadFile{File: file, ctx: ctx, cancel: cancel, maxSize: 1000}, body)
			if (err != nil) != tt.wantErr || (ctx.Err() != nil) != tt.wantErr {
				t.Fatalf("copy error = %v, download canceled = %v, want both %v", err, ctx.Err() != nil, tt.wantErr)
			}
			info, err := file.Stat()
			if err != nil {
				t.Fatal(err)
			}
			if info.Size() != tt.wantSize {
				t.Fatalf("file holds %d bytes, want %d", info.Size(), tt.wantSize)
			}
		})
	}
}

// whatsmeow hashes and decrypts the saved file without looking at the context,
// so an expired deadline has to stop those reads.
func TestDownloadFileStopsReadingAfterCancellation(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "download")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	ctx, cancel := context.WithCancelCause(context.Background())
	f := downloadFile{File: file, ctx: ctx, cancel: cancel, maxSize: 1000}
	if _, err := io.Copy(f, strings.NewReader("encrypted bytes")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	cancel(nil)

	// The same io.Copy shape as whatsmeow's hash and MAC checks.
	if n, err := io.Copy(sha256.New(), f); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("read %d bytes with error %v, want none and context.Canceled", n, err)
	}
}

func TestBuildDownloadableMessageSetsDirectPath(t *testing.T) {
	mediaKey := []byte("media-key")
	fileSHA256 := []byte("file-sha")
	fileEncSHA256 := []byte("file-enc-sha")
	fileLength := uint64(1234)
	directPath := "/v/t62.7118-24/media.enc?ccb=11-4"

	tests := []struct {
		name      string
		mediaType string
		wantType  any
	}{
		{name: "Image", mediaType: "image", wantType: &waE2E.ImageMessage{}},
		{name: "Video", mediaType: "video", wantType: &waE2E.VideoMessage{}},
		{name: "VideoNote", mediaType: "video_note", wantType: &waE2E.VideoMessage{}},
		{name: "Audio", mediaType: "audio", wantType: &waE2E.AudioMessage{}},
		{name: "PTT", mediaType: "ptt", wantType: &waE2E.AudioMessage{}},
		{name: "Document", mediaType: "document", wantType: &waE2E.DocumentMessage{}},
		{name: "Sticker", mediaType: "sticker", wantType: &waE2E.StickerMessage{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := BuildDownloadableMessage(tt.mediaType, "https://mmg.whatsapp.net/ignored", directPath, "report.pdf", mediaKey, fileSHA256, fileEncSHA256, fileLength)
			if err != nil {
				t.Fatalf("BuildDownloadableMessage() error = %v", err)
			}
			if got.GetDirectPath() != directPath {
				t.Fatalf("directPath = %q, want %q", got.GetDirectPath(), directPath)
			}
			switch tt.wantType.(type) {
			case *waE2E.ImageMessage:
				if _, ok := got.(*waE2E.ImageMessage); !ok {
					t.Fatalf("message type = %T, want *waE2E.ImageMessage", got)
				}
			case *waE2E.VideoMessage:
				if _, ok := got.(*waE2E.VideoMessage); !ok {
					t.Fatalf("message type = %T, want *waE2E.VideoMessage", got)
				}
			case *waE2E.AudioMessage:
				if _, ok := got.(*waE2E.AudioMessage); !ok {
					t.Fatalf("message type = %T, want *waE2E.AudioMessage", got)
				}
			case *waE2E.DocumentMessage:
				if _, ok := got.(*waE2E.DocumentMessage); !ok {
					t.Fatalf("message type = %T, want *waE2E.DocumentMessage", got)
				}
			case *waE2E.StickerMessage:
				if _, ok := got.(*waE2E.StickerMessage); !ok {
					t.Fatalf("message type = %T, want *waE2E.StickerMessage", got)
				}
			}
		})
	}
}

func TestResolveMediaDirectPathFallsBackToURLRequestURI(t *testing.T) {
	storedDirectPath := "/stored/path.enc?auth=stored"
	mediaURL := "https://mmg.whatsapp.net/v/t62.7118-24/media.enc?ccb=11-4&oh=token"
	wantFallback := "/v/t62.7118-24/media.enc?ccb=11-4&oh=token"

	if got := ResolveMediaDirectPath(storedDirectPath, mediaURL); got != storedDirectPath {
		t.Fatalf("ResolveMediaDirectPath() = %q, want stored direct path %q", got, storedDirectPath)
	}
	if got := ResolveMediaDirectPath("", mediaURL); got != wantFallback {
		t.Fatalf("ResolveMediaDirectPath() = %q, want URL request URI %q", got, wantFallback)
	}
	if got := ResolveMediaDirectPath("", "://not-a-url"); got != "" {
		t.Fatalf("ResolveMediaDirectPath() = %q, want empty for invalid URL", got)
	}
}

func strPtr(value string) *string {
	return &value
}
