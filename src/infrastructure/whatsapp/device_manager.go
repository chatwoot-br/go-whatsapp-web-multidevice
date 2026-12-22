package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/utils"
	fiberUtils "github.com/gofiber/fiber/v2/utils"
	"github.com/sirupsen/logrus"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// DeviceManager keeps a registry of active device instances.
type DeviceManager struct {
	mu       sync.RWMutex
	devices  map[string]*DeviceInstance
	store    *sqlstore.Container
	keys     *sqlstore.Container
	storage  domainChatStorage.IChatStorageRepository
	initted  bool
	initOnce sync.Once
}

func NewDeviceManager(store *sqlstore.Container, keys *sqlstore.Container, chatStorageRepo domainChatStorage.IChatStorageRepository) *DeviceManager {
	return &DeviceManager{
		devices: make(map[string]*DeviceInstance),
		store:   store,
		keys:    keys,
		storage: chatStorageRepo,
	}
}

func (m *DeviceManager) AddDevice(instance *DeviceInstance) {
	if instance == nil || instance.ID() == "" {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.devices[instance.ID()] = instance

	// Persist registry entry if available
	if m.storage != nil {
		_ = m.storage.SaveDeviceRecord(&domainChatStorage.DeviceRecord{
			DeviceID:    instance.ID(),
			DisplayName: instance.DisplayName(),
			JID:         instance.JID(),
			CreatedAt:   instance.CreatedAt(),
			UpdatedAt:   time.Now(),
		})
	}
}

func (m *DeviceManager) GetDevice(id string) (*DeviceInstance, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	instance, ok := m.devices[id]
	return instance, ok
}

func (m *DeviceManager) getDeviceByJID(jid string) (*DeviceInstance, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, inst := range m.devices {
		if inst != nil && inst.JID() == jid {
			return inst, true
		}
	}
	return nil, false
}

// IsHealthy returns true if the device manager is initialized and has a valid store connection.
// Note: This is a service initialization check, not a live connectivity check.
// Returning true indicates the internal store is ready, but does not guarantee
// that any WhatsApp device connections are currently active or authenticated.
func (m *DeviceManager) IsHealthy() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.store != nil
}

// DefaultDevice returns the only registered device when running in single-device mode.
func (m *DeviceManager) DefaultDevice() *DeviceInstance {
	if m == nil {
		return nil
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	if len(m.devices) != 1 {
		return nil
	}

	for _, inst := range m.devices {
		return inst
	}

	return nil
}

// ResolveDevice attempts to locate a device by ID or falls back to the default/only device.
// It returns the resolved instance, the ID used, or an error when no suitable device is found.
func (m *DeviceManager) ResolveDevice(deviceID string) (*DeviceInstance, string, error) {
	if m == nil {
		return nil, "", fmt.Errorf("device manager not initialized")
	}

	trimmedID := strings.TrimSpace(deviceID)
	if trimmedID != "" {
		if inst, ok := m.GetDevice(trimmedID); ok && inst != nil {
			return inst, trimmedID, nil
		}
		if inst, ok := m.getDeviceByJID(trimmedID); ok && inst != nil {
			return inst, inst.ID(), nil
		}
		return nil, trimmedID, fmt.Errorf("device %s not found", trimmedID)
	}

	if inst := m.DefaultDevice(); inst != nil {
		return inst, inst.ID(), nil
	}

	return nil, "", fmt.Errorf("device id is required")
}

// RemoveDevice returns the slot it took off the list, or nil.
func (m *DeviceManager) RemoveDevice(id string) *DeviceInstance {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := m.devices[id]
	delete(m.devices, id)

	if m.storage != nil && strings.TrimSpace(id) != "" {
		_ = m.storage.DeleteDeviceRecord(id)
	}
	return removed
}

// DisconnectAndRemove takes a slot off the list and ends its connection for good. The session stays saved,
// so WhatsApp keeps the device linked: adding it again or restarting the gateway logs it in once more.
func (m *DeviceManager) DisconnectAndRemove(id string) {
	// Leaving the list comes before reading the client. EnsureClient sets a client and then checks the
	// list, so a client built during the removal is seen by one of the two.
	if removed := m.RemoveDevice(id); removed != nil {
		closeForGood(removed.GetClient())
	}
}

// forgetUnlinked removes a device that was unlinked on the phone, with its keys and the chat data of its
// number. The data stays while another device has the same number linked, since both store it under that
// number.
func (m *DeviceManager) forgetUnlinked(instance *DeviceInstance) {
	// Leaving the list comes before the check: of two devices unlinked together, the last one to leave
	// finds no other and deletes the data. Their sessions cannot tell, since whatsmeow announces a
	// logout before it deletes the session.
	m.removeDevicesOf(instance.GetClient())

	number, storage := instance.JID(), instance.GetChatStorage()
	if number == "" {
		return
	}
	m.deleteUnlinkedKeys(number, sessionOf(instance))
	if storage == nil {
		return
	}
	if m.linkedOnListedDevice(number) {
		logrus.Infof("[REMOTE_LOGOUT] Kept the chat data of %s, which another device has linked", number)
		return
	}
	if err := storage.DeleteDeviceData(number); err != nil {
		logrus.Errorf("[REMOTE_LOGOUT] Failed to delete the chat data of %s: %v", number, err)
		return
	}
	logrus.Infof("[REMOTE_LOGOUT] Deleted the chat data of %s", number)
}

// deleteUnlinkedKeys deletes from the separate keys store what whatsmeow leaves there: a session restored
// when the gateway started is deleted from the main store alone. The keys of the number's other linked
// sessions stay.
//
// The caller reads session before this reads the main store: whatsmeow may be deleting it meanwhile, and
// clears its ID only once the row is gone.
func (m *DeviceManager) deleteUnlinkedKeys(number, session string) {
	if m.keys == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), purgeTimeout)
	defer cancel()
	saved, err := m.store.GetAllDevices(ctx)
	if err != nil {
		logrus.Errorf("[REMOTE_LOGOUT] Kept the keys of %s, since the linked sessions could not be read: %v", number, err)
		return
	}
	linked := make(map[string]bool)
	for _, device := range saved {
		linked[device.ID.String()] = device.ID.String() != session
	}
	var deleted domainDevice.LogoutResult
	if err := deleteSavedSessions(ctx, []*sqlstore.Container{m.keys}, number, linked, &deleted); err != nil {
		logrus.Errorf("[REMOTE_LOGOUT] Failed to delete the keys of %s: %v", number, err)
		return
	}
	logrus.Infof("[REMOTE_LOGOUT] Deleted the keys of %v", deleted.DeletedLocally)
}

// removeDevicesOf finds devices by client because, after a restart, the first client's events reach an
// instance whose ID is not the listed one.
func (m *DeviceManager) removeDevicesOf(client *whatsmeow.Client) {
	if client == nil {
		// Devices waiting to be paired have no client either.
		return
	}
	for _, listed := range m.ListDevices() {
		if listed.GetClient() == client {
			m.RemoveDevice(listed.ID())
		}
	}
}

func (m *DeviceManager) linkedOnListedDevice(number string) bool {
	for _, listed := range m.ListDevices() {
		client := listed.GetClient()
		if client == nil || client.Store == nil {
			continue
		}
		// Read once: whatsmeow clears the ID when it deletes a session.
		if id := client.Store.ID; id != nil && id.ToNonAD().String() == number {
			return true
		}
	}
	return false
}

const (
	// disconnectWait covers the five seconds whatsmeow gives running handlers. Past it, Disconnect is
	// waiting for a redial, which has no time limit when WhatsApp accepts it and never answers.
	disconnectWait = 6 * time.Second
	purgeTimeout   = 30 * time.Second
)

var errOlderSession = errors.New("an older session of this number has no connection to log it out with")

// PurgeDevice logs a slot out. WhatsApp unlinks the device when it can be reached, and in any case this
// server deletes the sessions and keys saved for the slot's number, the chat data of that number and the
// slot itself.
// A slot whose session or chat data could not be deleted stays listed: the next start would bring the
// session back, and only a listed slot still tells which number its ID stands for.
// Callers can also name the slot by its JID, so the result carries the ID of the slot that was logged out.
func (m *DeviceManager) PurgeDevice(ctx context.Context, deviceID string) (domainDevice.LogoutResult, error) {
	result := domainDevice.LogoutResult{DeviceID: deviceID, RevokedOnWhatsApp: []string{}, DeletedLocally: []string{}}
	if deviceID == "" {
		return result, fmt.Errorf("device id is required")
	}

	instance, found := m.GetDevice(deviceID)
	if !found {
		if instance = m.slotByJID(deviceID); instance != nil {
			deviceID = instance.ID()
			result.DeviceID = deviceID
		}
	}
	number := pairedNumber(deviceID, instance)
	var client *whatsmeow.Client
	if instance != nil {
		client = instance.GetClient()
	}
	session := sessionOf(instance)

	revokeErr := whatsmeow.ErrNotConnected
	// Logout waits for a redial in progress, however long it takes. ConnectionState does not.
	if connected, _ := client.ConnectionState(); connected {
		revokeErr = client.Logout(ctx)
	}
	if revokedOnWhatsApp(revokeErr) {
		if session != "" {
			result.RevokedOnWhatsApp = append(result.RevokedOnWhatsApp, session)
		}
		// Whatever else is deleted below is an older session, which no client uses.
		revokeErr = errOlderSession
	}

	// An unanswered logout request can use up the caller's whole deadline.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), purgeTimeout)
	defer cancel()
	err := endSession(ctx, client)
	if err == nil {
		if session != "" {
			result.DeletedLocally = append(result.DeletedLocally, session)
		}
		err = deleteSavedSessions(ctx, []*sqlstore.Container{m.store, m.keys}, number, m.sessionsInUse(instance), &result)
	}
	if len(result.DeletedLocally) > len(result.RevokedOnWhatsApp) {
		result.WhatsAppError = revokeErr.Error()
		logrus.WithError(revokeErr).Warnf("[DEVICE_MANAGER] device %s had a session deleted that WhatsApp did not revoke", deviceID)
	}
	if err != nil {
		return result, fmt.Errorf("device %s stays listed, since its session could not be deleted from this server (revoked on WhatsApp: %t): %w",
			deviceID, len(result.RevokedOnWhatsApp) > 0, err)
	}

	if err = m.deleteChatData(deviceID, number); err != nil {
		if instance != nil {
			// whatsmeow refuses to pair a client whose session was deleted. The slot needs a new one.
			instance.SetClient(nil)
		}
		return result, fmt.Errorf("the session of device %s was deleted from this server, but its chat data was not: %w", deviceID, err)
	}
	// A request may have given the slot a client after the logout read the one above.
	if removed := m.RemoveDevice(deviceID); removed != nil && removed.GetClient() != client {
		closeForGood(removed.GetClient())
	}
	return result, nil
}

// deleteChatData deletes what is stored under a slot's number, and under its ID, which stands in for the
// number until the slot is paired. The data stays while another device has the number linked. A logout has
// to delete its own session first: of two that run together, the last one then finds no other.
func (m *DeviceManager) deleteChatData(deviceID, number string) error {
	if m.storage == nil {
		return nil
	}
	owners := []string{deviceID}
	if number != "" && number != deviceID {
		owners = append(owners, number)
	}
	for _, owner := range owners {
		if m.linkedOnListedDevice(owner) {
			logrus.Infof("[DEVICE_MANAGER] Kept the chat data of %s, which another device has linked", owner)
			continue
		}
		if err := m.storage.DeleteDeviceData(owner); err != nil {
			return err
		}
	}
	return nil
}

// slotByJID finds the slot that a JID belongs to. A JID with the linked device's suffix names one session,
// so it does not match another slot paired with the same number.
func (m *DeviceManager) slotByJID(jid string) *DeviceInstance {
	for _, instance := range m.ListDevices() {
		instance.RefreshIdentity()
		if instance.JID() == jid || sessionOf(instance) == jid {
			return instance
		}
	}
	return nil
}

// sessionOf returns the JID of the session a slot's client uses, which is empty before pairing.
func sessionOf(instance *DeviceInstance) string {
	if instance == nil {
		return ""
	}
	if client := instance.GetClient(); client != nil && client.Store != nil {
		// Read once: whatsmeow clears the ID when it deletes a session.
		if id := client.Store.ID; id != nil {
			return id.String()
		}
	}
	return ""
}

// pairedNumber returns the JID a slot is paired with, without the linked device's suffix. Slots can be
// named freely, so their ID only counts when it is itself a JID.
func pairedNumber(deviceID string, instance *DeviceInstance) string {
	if instance != nil {
		instance.RefreshIdentity()
		if jid := instance.JID(); jid != "" {
			return jid
		}
	}
	// ParseJID reads bare digits as a server name.
	if jid, err := types.ParseJID(deviceID); err == nil && jid.User != "" {
		return jid.ToNonAD().String()
	}
	return ""
}

// revokedOnWhatsApp tells whether WhatsApp confirmed a logout. whatsmeow deletes the session only after
// that, and marks a failure to do so with nothing but this prefix.
func revokedOnWhatsApp(logoutErr error) bool {
	return logoutErr == nil || strings.HasPrefix(logoutErr.Error(), "error deleting data from store")
}

// sessionsInUse lists the sessions that belong to the clients of other slots, since two slots can be
// paired with the same number.
func (m *DeviceManager) sessionsInUse(except *DeviceInstance) map[string]bool {
	inUse := make(map[string]bool)
	for _, instance := range m.ListDevices() {
		if instance != except {
			inUse[sessionOf(instance)] = true
		}
	}
	return inUse
}

// endSession stops a client and deletes its session. The client holds a copy, which it would use to log
// in and save itself again if only the stored rows were deleted.
func endSession(ctx context.Context, client *whatsmeow.Client) error {
	if client == nil {
		return nil
	}
	disconnect(client)
	if client.Store != nil && client.Store.ID != nil {
		if err := client.Store.Delete(ctx); err != nil {
			return err
		}
	}
	// A redial that had already passed whatsmeow's check for a deleted session can still connect.
	go client.Disconnect()
	return nil
}

// closing orders the mark closeForGood leaves with the reads of dials in progress.
var closing sync.Mutex

// closeForGood disconnects a client and keeps whoever still holds it, such as the five-minute check or a
// request in progress, from connecting it again. The session stays saved, and a new client can use it.
func closeForGood(client *whatsmeow.Client) {
	if client == nil {
		return
	}
	// whatsmeow reads Deleted before it dials, and newClient has it read again before the login, so neither a
	// new dial nor one that WhatsApp answers late logs in. The number can be connected again by then, and a
	// second login for the same session makes the gateway exit. Disconnect waits for a dial in progress, so
	// the mark comes before it.
	closing.Lock()
	client.Store.Deleted = true
	closing.Unlock()
	disconnect(client)
}

// disconnect returns after disconnectWait at the latest. The connection then closes when the redial it was
// waiting for ends.
func disconnect(client *whatsmeow.Client) {
	disconnected := make(chan struct{})
	go func() {
		client.Disconnect()
		close(disconnected)
	}()
	select {
	case <-disconnected:
	case <-time.After(disconnectWait):
	}
}

// deleteSavedSessions deletes every session saved for a number, and the keys that go with it, from the given
// stores. An older session left in the main store would bring the slot back at the next start.
func deleteSavedSessions(ctx context.Context, stores []*sqlstore.Container, number string, keep map[string]bool, result *domainDevice.LogoutResult) error {
	if number == "" {
		return nil
	}
	var errs error
	for _, container := range stores {
		if container == nil {
			continue
		}
		devices, err := container.GetAllDevices(ctx)
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		for _, device := range devices {
			if device.ID == nil || device.ID.ToNonAD().String() != number || keep[device.ID.String()] {
				continue
			}
			session := device.ID.String()
			if err := container.DeleteDevice(ctx, device); err != nil {
				errs = errors.Join(errs, err)
			} else if !slices.Contains(result.DeletedLocally, session) {
				result.DeletedLocally = append(result.DeletedLocally, session)
			}
		}
	}
	return errs
}

// CreateDevice registers a new device placeholder so routes can be scoped strictly by device_id.
func (m *DeviceManager) CreateDevice(ctx context.Context, requestedID string) (*DeviceInstance, error) {
	if m == nil {
		return nil, fmt.Errorf("device manager not initialized")
	}

	id := requestedID
	if id == "" {
		id = fiberUtils.UUID()
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.devices[id]; exists {
		return nil, fmt.Errorf("device %s already exists", id)
	}

	instance := NewDeviceInstance(id, nil, newDeviceChatStorage(id, m.storage))
	m.devices[id] = instance

	if m.storage != nil {
		if err := m.storage.SaveDeviceRecord(&domainChatStorage.DeviceRecord{
			DeviceID:    id,
			DisplayName: instance.DisplayName(),
			JID:         instance.JID(),
			CreatedAt:   instance.CreatedAt(),
			UpdatedAt:   instance.CreatedAt(),
		}); err != nil {
			logrus.WithError(err).Warnf("[DEVICE_MANAGER] failed to persist device %s", id)
		}
	}

	logrus.WithContext(ctx).Infof("[DEVICE_MANAGER] created device placeholder %s", id)
	return instance, nil
}

func (m *DeviceManager) ListDevices() []*DeviceInstance {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make([]*DeviceInstance, 0, len(m.devices))
	for _, instance := range m.devices {
		result = append(result, instance)
	}

	// Sort by CreatedAt ascending (oldest first) for stable UI ordering.
	// Use ID as tie-breaker when CreatedAt is equal.
	slices.SortFunc(result, func(a, b *DeviceInstance) int {
		if cmp := a.CreatedAt().Compare(b.CreatedAt()); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID(), b.ID())
	})

	return result
}

// LoadExistingDevices registers existing device records in the store container without connecting them.
// This keeps the registry aware of all device IDs even before their clients are initialized.
func (m *DeviceManager) LoadExistingDevices(ctx context.Context) error {
	if m == nil || m.store == nil {
		return fmt.Errorf("device manager not initialized")
	}

	m.initOnce.Do(func() {
		m.initted = true
	})

	sessions, sessionsErr := m.store.GetAllDevices(ctx)

	// Load from persisted registry
	if m.storage != nil {
		records, err := m.storage.ListDeviceRecords()
		if err != nil {
			logrus.WithError(err).Warn("[DEVICE_MANAGER] failed to load device registry")
		} else {
			logrus.Infof("[DEVICE_MANAGER] discovered %d device records in registry", len(records))
			fillMissingJIDs(records, sessions)
			m.loadFromRegistry(records)
		}
	}

	// Load from WhatsMeow store
	if sessionsErr != nil {
		return sessionsErr
	}

	logrus.Infof("[DEVICE_MANAGER] discovered %d device records in store", len(sessions))
	for _, dev := range sessions {
		if dev == nil || dev.ID == nil {
			continue
		}
		// Use NonAD JID to match with devices table which stores NonAD format
		jid := dev.ID.ToNonAD().String()

		// Check if device already exists by ID or JID
		m.mu.RLock()
		existingByID := m.devices[jid]
		var matchedDevice *DeviceInstance
		for _, inst := range m.devices {
			if inst.JID() == jid {
				matchedDevice = inst
				break
			}
		}
		m.mu.RUnlock()

		// Skip if already matched. The device paired with this number comes before one that is only named
		// after it, or both would connect the same session.
		if matchedDevice != nil {
			continue
		}
		if existingByID != nil {
			m.applyStoreJID(existingByID, jid)
			continue
		}

		// A session that no device names is listed on its own, never given to a device without a JID: nothing
		// tells which number such a device was paired with, if any. A number removed with DELETE /devices keeps
		// its session, which would otherwise come back under the next device added without pairing.
		instance := NewDeviceInstance(jid, nil, newDeviceChatStorage(jid, m.storage))
		m.applyStoreJID(instance, jid)
		m.AddDevice(instance)
	}

	return nil
}

func (m *DeviceManager) applyStoreJID(instance *DeviceInstance, jid string) {
	if instance == nil || jid == "" {
		return
	}
	instance.mu.Lock()
	instance.jid = jid
	instance.mu.Unlock()
	instance.SetChatStorage(newDeviceChatStorage(jid, m.storage))
}

// fillMissingJIDs gives a record without a JID the number its ID names, when that number has a session no
// other record is paired with. Versions up to v8.9.0+6 saved devices named by a JID without theirs, and
// loadFromRegistry only hands the first session's client to a record that has it.
func fillMissingJIDs(records []*domainChatStorage.DeviceRecord, sessions []*store.Device) {
	unclaimed := make(map[string]bool)
	for _, session := range sessions {
		if session != nil && session.ID != nil {
			unclaimed[session.ID.ToNonAD().String()] = true
		}
	}
	for _, rec := range records {
		if rec != nil {
			delete(unclaimed, rec.JID)
		}
	}
	for _, rec := range records {
		if rec == nil || rec.JID != "" {
			continue
		}
		if number := pairedNumber(rec.DeviceID, nil); unclaimed[number] {
			rec.JID = number
			delete(unclaimed, number)
		}
	}
}

// loadFromRegistry loads devices from the registry, handling deduplication.
func (m *DeviceManager) loadFromRegistry(records []*domainChatStorage.DeviceRecord) {
	// Collect JIDs from manual devices (device_id doesn't contain @)
	manualDeviceJIDs := make(map[string]bool)
	for _, rec := range records {
		if rec == nil || strings.TrimSpace(rec.DeviceID) == "" {
			continue
		}
		if !strings.Contains(rec.DeviceID, "@") && rec.JID != "" {
			manualDeviceJIDs[rec.JID] = true
		}
	}

	// Load devices, removing auto-created duplicates
	seenJIDs := make(map[string]bool)
	for _, rec := range records {
		if rec == nil || strings.TrimSpace(rec.DeviceID) == "" {
			continue
		}

		// Skip auto-created devices if manual device with same JID exists
		isAutoCreated := strings.Contains(rec.DeviceID, "@") && (rec.JID == "" || rec.JID == rec.DeviceID)
		if isAutoCreated && manualDeviceJIDs[rec.DeviceID] {
			logrus.Warnf("[DEVICE_MANAGER] removing auto-created device %s", rec.DeviceID)
			_ = m.storage.DeleteDeviceRecord(rec.DeviceID)
			continue
		}

		// Skip duplicate JIDs
		if rec.JID != "" {
			if seenJIDs[rec.JID] {
				logrus.Warnf("[DEVICE_MANAGER] removing duplicate JID device %s", rec.DeviceID)
				_ = m.storage.DeleteDeviceRecord(rec.DeviceID)
				continue
			}
			seenJIDs[rec.JID] = true
		}

		// Check if a device with this JID already exists in memory (from InitWaCLI)
		m.mu.RLock()
		var existingByJID *DeviceInstance
		for _, inst := range m.devices {
			if rec.JID != "" && inst.JID() == rec.JID {
				existingByJID = inst
				break
			}
		}
		m.mu.RUnlock()

		// If device with matching JID exists, remove it and use the registry device
		if existingByJID != nil {
			m.mu.Lock()
			delete(m.devices, existingByJID.ID())
			m.mu.Unlock()
			logrus.Infof("[DEVICE_MANAGER] replacing in-memory device %s with registry device %s", existingByJID.ID(), rec.DeviceID)
		}

		// Create device instance
		storageDeviceID := rec.DeviceID
		if rec.JID != "" {
			storageDeviceID = rec.JID
		}
		instance := NewDeviceInstance(rec.DeviceID, nil, newDeviceChatStorage(storageDeviceID, m.storage))
		instance.displayName = rec.DisplayName
		instance.jid = rec.JID

		// If we had an existing device with client, transfer the client
		if existingByJID != nil {
			if client := existingByJID.GetClient(); client != nil {
				instance.SetClient(client)
				instance.RefreshIdentity()
			}
		}

		m.AddDevice(instance)
	}
}

// EnsureDefault registers the current global client as the default device if present.
// It checks both by device ID and by JID to avoid creating duplicates.
func (m *DeviceManager) EnsureDefault(client *DeviceInstance) {
	if client == nil || client.ID() == "" {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Check if device exists by ID
	if _, ok := m.devices[client.ID()]; ok {
		return
	}

	// Check if any existing device has matching JID
	clientJID := client.JID()
	if clientJID != "" {
		for _, inst := range m.devices {
			if inst.JID() == clientJID {
				// Update existing device with the new client
				inst.SetClient(client.GetClient())
				return
			}
		}
	}

	m.devices[client.ID()] = client
}

// EnsureClient returns a device instance with an initialized WhatsApp client.
// It lazily creates the underlying store device and registers event handlers.
func (m *DeviceManager) EnsureClient(ctx context.Context, deviceID string) (*DeviceInstance, error) {
	if m == nil {
		return nil, fmt.Errorf("device manager not initialized")
	}

	inst := m.ensureInstance(deviceID)

	// Requests for the same number wait here while the first one builds the client, and then use it. Two
	// clients would log in with the same session: WhatsApp ends the first login as replaced, and the
	// gateway exits on that event.
	inst.clientBuild.Lock()
	defer inst.clientBuild.Unlock()

	if inst.GetClient() == nil {
		if err := m.buildClient(ctx, inst, deviceID); err != nil {
			return nil, err
		}
	}
	inst.RefreshIdentity()

	// A device removed while its client was being built had none to disconnect. Nobody may connect that
	// client, neither the request that built it nor one that waited for it.
	if listed, _ := m.GetDevice(inst.ID()); listed != inst {
		return nil, fmt.Errorf("device %s was removed", deviceID)
	}
	return inst, nil
}

func (m *DeviceManager) buildClient(ctx context.Context, inst *DeviceInstance, deviceID string) error {
	storeDevice, err := m.getOrCreateStoreDevice(ctx, deviceID)
	if err != nil {
		return err
	}

	configureDeviceProps()

	attachKeysStore(ctx, m.store, m.keys, storeDevice)

	client := newClient(storeDevice, fmt.Sprintf("Client-%s", deviceID))

	// Configure proxy if specified
	if config.WhatsappProxyURL != "" {
		proxyOpts := whatsmeow.SetProxyOptions{
			NoWebsocket: config.WhatsappProxyNoWebsocket,
			OnlyLogin:   config.WhatsappProxyOnlyLogin,
			NoMedia:     config.WhatsappProxyNoMedia,
		}
		if err := client.SetProxyAddress(config.WhatsappProxyURL, proxyOpts); err != nil {
			logrus.Warnf("[DEVICE_MANAGER] Failed to set proxy for device %s: %v", deviceID, utils.RedactURLError(err, config.WhatsappProxyURL))
		} else {
			logrus.Infof("[DEVICE_MANAGER] Proxy configured for device %s: %s", deviceID, utils.RedactURLCredentials(config.WhatsappProxyURL))
		}
	}

	repo := inst.GetChatStorage()
	if repo == nil {
		repo = newDeviceChatStorage(deviceID, m.storage)
		inst.SetChatStorage(repo)
	}

	// handler() detaches from this context internally (event handlers outlive
	// the caller's scope — EnsureClient is reached from request-scoped paths
	// like /app/login), so no detach is needed here.
	client.AddEventHandler(func(rawEvt any) {
		handler(ctx, inst, rawEvt)
	})

	inst.SetOnLoggedOut(func() { m.forgetUnlinked(inst) })

	inst.SetClient(client)
	return nil
}

func (m *DeviceManager) ensureInstance(deviceID string) *DeviceInstance {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Check by device ID first
	if inst, ok := m.devices[deviceID]; ok {
		if inst.GetChatStorage() == nil {
			storageDeviceID := inst.JID()
			if storageDeviceID == "" {
				storageDeviceID = deviceID
			}
			inst.SetChatStorage(newDeviceChatStorage(storageDeviceID, m.storage))
		}
		return inst
	}

	// Check if any existing device has this as its JID (deviceID might be a JID)
	for _, inst := range m.devices {
		if inst.JID() == deviceID {
			if inst.GetChatStorage() == nil {
				storageDeviceID := inst.JID()
				if storageDeviceID == "" {
					storageDeviceID = inst.ID()
				}
				inst.SetChatStorage(newDeviceChatStorage(storageDeviceID, m.storage))
			}
			return inst
		}
	}

	inst := NewDeviceInstance(deviceID, nil, newDeviceChatStorage(deviceID, m.storage))
	m.devices[deviceID] = inst
	return inst
}

func (m *DeviceManager) getOrCreateStoreDevice(ctx context.Context, deviceID string) (*store.Device, error) {
	if m.store == nil {
		return nil, fmt.Errorf("store container is nil")
	}

	// A session serves one device. A paired device reuses the one of its number, whatever number its ID
	// names. An unpaired one reuses the one its ID names, unless another device is paired with that number.
	id, named := deviceID, pairedNumber(deviceID, nil)
	paired, taken := "", false
	m.mu.RLock()
	for _, inst := range m.devices {
		if inst.ID() == deviceID {
			paired = inst.JID()
		} else if named != "" && inst.JID() == named {
			taken = true
		}
	}
	m.mu.RUnlock()
	if paired == "" && taken {
		return m.store.NewDevice(), nil
	}
	if paired != "" && paired != named {
		id = paired
	}

	if jid, err := types.ParseJID(id); err == nil {
		if dev, err := findStoreDeviceByJID(ctx, m.store, jid); err != nil || dev != nil {
			return dev, err
		}
	}

	return m.store.NewDevice(), nil
}

func findStoreDeviceByJID(ctx context.Context, container *sqlstore.Container, jid types.JID) (*store.Device, error) {
	if container == nil || jid.IsEmpty() {
		return nil, nil
	}

	if dev, err := container.GetDevice(ctx, jid); err != nil {
		return nil, err
	} else if dev != nil {
		return dev, nil
	}

	devices, err := container.GetAllDevices(ctx)
	if err != nil {
		return nil, err
	}

	targetJID := jid.ToNonAD().String()
	for _, dev := range devices {
		if dev != nil && dev.ID != nil && dev.ID.ToNonAD().String() == targetJID {
			return dev, nil
		}
	}
	return nil, nil
}

func configureDeviceProps() {
	osName := fmt.Sprintf("%s %s", config.AppOs, config.AppVersion)
	store.DeviceProps.PlatformType = &config.AppPlatform
	store.DeviceProps.Os = &osName

	// Phase 1: Enable maximum history sync on initial pairing
	// This requests up to 1 year of history instead of default 3 months
	// Only affects NEW device pairings - existing devices need re-pairing
	store.DeviceProps.RequireFullSync = proto.Bool(true)

	// Enable ON_DEMAND history sync capability (experimental)
	// These flags may enable the server to respond to BuildHistorySyncRequest() calls
	// See: https://github.com/tulir/whatsmeow/issues/654
	if store.DeviceProps.HistorySyncConfig != nil {
		store.DeviceProps.HistorySyncConfig.OnDemandReady = proto.Bool(true)
		store.DeviceProps.HistorySyncConfig.CompleteOnDemandReady = proto.Bool(true)
	}

	logrus.Info("[DEVICE_PROPS] Configured: RequireFullSync=true, OnDemandReady=true")
}

// StoreInfo returns configured store URIs for observability.
func (m *DeviceManager) StoreInfo() (dbURI, keysURI string) {
	if m == nil {
		return "", ""
	}
	return config.DBURI, config.DBKeysURI
}
