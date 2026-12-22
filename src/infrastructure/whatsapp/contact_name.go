package whatsapp

import (
	"cmp"
	"context"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// ContactName returns the name the number's phone knows a contact by: the one saved in its address book, then the
// one the contact gives itself. It returns "" for a contact without a name.
func ContactName(ctx context.Context, client *whatsmeow.Client, jid types.JID) string {
	if client == nil || client.Store == nil || client.Store.Contacts == nil || jid.IsEmpty() {
		return ""
	}

	// WhatsApp keeps a contact under its phone number, its hidden identifier (LID) or both.
	alternative, err := client.Store.GetAltJID(ctx, jid)
	if err != nil {
		log.Debugf("Failed to find the other JID of contact %s: %v", jid, err)
	}
	var saved, other types.ContactInfo
	if saved, err = client.Store.Contacts.GetContact(ctx, jid); err != nil {
		log.Debugf("Failed to read contact %s: %v", jid, err)
	}
	if !alternative.IsEmpty() {
		if other, err = client.Store.Contacts.GetContact(ctx, alternative); err != nil {
			log.Debugf("Failed to read contact %s: %v", alternative, err)
		}
	}
	return cmp.Or(saved.FullName, other.FullName, saved.PushName, other.PushName, saved.BusinessName, other.BusinessName)
}

// NamedAfterNumber tells whether a chat with somebody else has the number's own profile name. Up to v8.9.0+7 a chat
// was stored that way when its first message was sent from the phone.
func NamedAfterNumber(client *whatsmeow.Client, chatJID types.JID, chatName string) bool {
	if client == nil || client.Store == nil || client.Store.ID == nil {
		return false
	}
	return chatName == client.Store.PushName && chatJID.User != client.Store.ID.User
}
