package chatstorage

import (
	"testing"
	"time"
)

// Intent (CHA-185): a chat with a phone number keeps that number as its name when the history's chat with the same
// contact's hidden identifier (LID), which only the identifier's digits name, is merged into it.
func TestMergeLIDChat_KeepsNumberOverHiddenIdentifier(t *testing.T) {
	repo, db := newTestRepo(t)

	device := "6289605618701@s.whatsapp.net"
	lidJID := "920000000977@lid"
	phoneJID := "6281200000009@s.whatsapp.net"
	sent := time.Date(2026, 12, 21, 13, 12, 0, 0, time.UTC)

	insertChat(t, db, device, phoneJID, "6281200000009", sent)
	insertChat(t, db, device, lidJID, "920000000977", sent.Add(-24*time.Hour))
	insertMessage(t, db, "3EB0A1B2C3D4E5F60701", lidJID, device, lidJID, "Bom dia! O pedido 1042 já saiu?", sent.Add(-24*time.Hour))

	if err := repo.MergeLIDChat(device, lidJID, phoneJID); err != nil {
		t.Fatalf("MergeLIDChat: %v", err)
	}

	var name string
	if err := db.QueryRow(`SELECT name FROM chats WHERE jid=? AND device_id=?`, phoneJID, device).Scan(&name); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if name != "6281200000009" {
		t.Errorf("merged chat name = %q, want the phone number 6281200000009", name)
	}
}
