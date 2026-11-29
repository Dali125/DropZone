package discovery

import (
	"encoding/base64"
	"encoding/binary"
	"net"
	"slices"
	"sort"
	"sync"
	"time"
)

type DeviceState string

const (
	StateDiscovering  DeviceState = "DISCOVERING"
	StateAvailable    DeviceState = "AVAILABLE"
	StateConnecting   DeviceState = "CONNECTING"
	StateConnected    DeviceState = "CONNECTED"
	StateTransferring DeviceState = "TRANSFERRING"
	StateUnavailable  DeviceState = "UNAVAILABLE"
)

type DiscoverySource string

const (
	SourceBLE  DiscoverySource = "BLE"
	SourceMDNS DiscoverySource = "MDNS"
)

// Endpoint represents a reachable TCP/IP socket address candidate.
type Endpoint struct {
	IP   string `json:"ip"`
	Port int    `json:"port"`
}

// DeviceRecord is the unified deduplicated view of a discovered peer.
type DeviceRecord struct {
	DeviceID         string            `json:"device_id"`
	DeviceIDTag      [4]byte           `json:"-"`
	DeviceTagHex     string            `json:"device_tag_hex"`
	Name             string            `json:"name"`
	DeviceType       string            `json:"device_type"`
	OS               string            `json:"os"`
	Fingerprint      string            `json:"fingerprint,omitempty"`
	MinVersion       int               `json:"min_version"`
	MaxVersion       int               `json:"max_version"`
	Capabilities     []string          `json:"capabilities"`
	Endpoints        []Endpoint        `json:"endpoints"`
	Sources          []DiscoverySource `json:"sources"`
	State            DeviceState       `json:"state"`
	BLEAddress       string            `json:"ble_address,omitempty"`
	BLERSSI          int               `json:"ble_rssi,omitempty"`
	LastSeenBLE      time.Time         `json:"last_seen_ble,omitempty"`
	LastSeenMDNS     time.Time         `json:"last_seen_mdns,omitempty"`
	LastSeen         time.Time         `json:"last_seen"`
	ReachableChecked bool              `json:"reachable_checked"`
}

// MDNSSighting contains parsed fields from an _dropzone._tcp.local. service discovery event.
type MDNSSighting struct {
	DeviceID     string
	Name         string
	DeviceType   string
	OS           string
	Fingerprint  string
	MinVersion   int
	MaxVersion   int
	Capabilities []string
	Port         int
	IPs          []net.IP
	TTL          time.Duration
}

// BLESighting contains parsed fields from a DropZone BLE advertisement (and optional GATT DeviceInfo).
type BLESighting struct {
	BLEAddress   string
	RSSI         int
	Payload      BLEPayload
	FullDeviceID string // populated if GATT DeviceInfo was resolved
	Name         string
	Port         int
	IPs          []string
	Capabilities []string
}

type RegistryEventType string

const (
	EventDiscovered RegistryEventType = "device.discovered"
	EventUpdated    RegistryEventType = "device.updated"
	EventLost       RegistryEventType = "device.lost"
)

type RegistryEvent struct {
	Type   RegistryEventType
	Device DeviceRecord
}

const (
	bleStaleAfter  = 15 * time.Second
	bleExpireAfter = 30 * time.Second
	mdnsDefaultTTL = 120 * time.Second
)

// Registry is the single source of truth for nearby peers, reconciling BLE and mDNS sightings.
type Registry struct {
	mu           sync.RWMutex
	localID      string
	devices      map[string]*DeviceRecord // keyed by canonical DeviceID, or "ble:<taghex>" while pending
	tagToID      map[uint32]string        // maps 4-byte tag to canonical DeviceID
	listeners    []func(RegistryEvent)
	nowFn        func() time.Time
}

func NewRegistry(localDeviceID string) *Registry {
	return &Registry{
		localID: localDeviceID,
		devices: make(map[string]*DeviceRecord),
		tagToID: make(map[uint32]string),
		nowFn:   time.Now,
	}
}

func (r *Registry) Subscribe(fn func(RegistryEvent)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listeners = append(r.listeners, fn)
}

func (r *Registry) UpsertMDNS(s MDNSSighting) {
	if s.DeviceID == "" || s.DeviceID == r.localID {
		return
	}
	now := r.nowFn()
	tag, hasTag := tagFromDeviceID(s.DeviceID)

	r.mu.Lock()
	rec, existed := r.devices[s.DeviceID]
	if !existed && hasTag {
		// Reconcile any pending BLE-only entry sharing this 4-byte tag.
		pendingKey := pendingBLEKey(tag)
		if pending, ok := r.devices[pendingKey]; ok {
			delete(r.devices, pendingKey)
			rec = pending
			rec.DeviceID = s.DeviceID
			existed = true
		}
	}

	if rec == nil {
		rec = &DeviceRecord{
			DeviceID: s.DeviceID,
		}
	}

	if hasTag {
		rec.DeviceIDTag = tag
		rec.DeviceTagHex = tagHex(tag)
		r.tagToID[tagUint32(tag)] = s.DeviceID
	}

	rec.Name = s.Name
	rec.DeviceType = s.DeviceType
	rec.OS = s.OS
	rec.Fingerprint = s.Fingerprint
	rec.MinVersion = s.MinVersion
	rec.MaxVersion = s.MaxVersion
	rec.Capabilities = append([]string(nil), s.Capabilities...)
	rec.Endpoints = mergeEndpoints(nil, s.IPs, s.Port)
	rec.Sources = addSource(rec.Sources, SourceMDNS)
	rec.LastSeenMDNS = now
	rec.LastSeen = now
	if rec.State == "" || rec.State == StateDiscovering || rec.State == StateUnavailable {
		if len(rec.Endpoints) > 0 {
			rec.State = StateAvailable
		} else {
			rec.State = StateDiscovering
		}
	}

	r.devices[s.DeviceID] = rec
	snap := rec.clone()
	listeners := slices.Clone(r.listeners)
	r.mu.Unlock()

	evType := EventDiscovered
	if existed {
		evType = EventUpdated
	}
	emitEvent(listeners, RegistryEvent{Type: evType, Device: snap})
}

func (r *Registry) UpsertBLE(s BLESighting) {
	now := r.nowFn()
	tag := s.Payload.DeviceIDTag
	if s.FullDeviceID == r.localID {
		return
	}

	r.mu.Lock()
	var key string
	if s.FullDeviceID != "" {
		key = s.FullDeviceID
		r.tagToID[tagUint32(tag)] = s.FullDeviceID
	} else if knownID, ok := r.tagToID[tagUint32(tag)]; ok {
		if knownID == r.localID {
			r.mu.Unlock()
			return
		}
		key = knownID
	} else {
		key = pendingBLEKey(tag)
	}

	rec, existed := r.devices[key]
	prevSourcesLen := 0
	prevState := DeviceState("")
	if existed {
		prevSourcesLen = len(rec.Sources)
		prevState = rec.State
	}
	if !existed && s.FullDeviceID != "" {
		if pending, ok := r.devices[pendingBLEKey(tag)]; ok {
			delete(r.devices, pendingBLEKey(tag))
			rec = pending
			rec.DeviceID = s.FullDeviceID
			existed = true
		}
	}

	if rec == nil {
		rec = &DeviceRecord{
			DeviceID: key,
		}
	}

	rec.DeviceIDTag = tag
	rec.DeviceTagHex = tagHex(tag)
	if s.Name != "" {
		rec.Name = s.Name
	} else if rec.Name == "" {
		rec.Name = "Nearby " + s.Payload.OS.String() + " (" + rec.DeviceTagHex + ")"
	}
	if rec.DeviceType == "" {
		rec.DeviceType = s.Payload.DeviceType.String()
	}
	if rec.OS == "" {
		rec.OS = s.Payload.OS.String()
	}
	if rec.MinVersion == 0 {
		rec.MinVersion = int(s.Payload.ProtoVersion)
	}
	if rec.MaxVersion == 0 {
		rec.MaxVersion = int(s.Payload.ProtoVersion)
	}
	rec.BLEAddress = s.BLEAddress
	rec.BLERSSI = s.RSSI
	rec.Sources = addSource(rec.Sources, SourceBLE)
	rec.LastSeenBLE = now
	rec.LastSeen = now

	if len(s.IPs) > 0 && s.Port > 0 {
		var parsed []net.IP
		for _, ipStr := range s.IPs {
			if ip := net.ParseIP(ipStr); ip != nil {
				parsed = append(parsed, ip)
			}
		}
		if len(parsed) > 0 {
			rec.Endpoints = mergeEndpoints(rec.Endpoints, parsed, s.Port)
		}
	}

	if rec.State == "" || rec.State == StateUnavailable {
		if len(rec.Endpoints) > 0 && s.FullDeviceID != "" {
			rec.State = StateAvailable
		} else {
			rec.State = StateDiscovering
		}
	}

	r.devices[key] = rec
	meaningfulChange := !existed || len(rec.Sources) != prevSourcesLen || rec.State != prevState
	snap := rec.clone()
	listeners := slices.Clone(r.listeners)
	r.mu.Unlock()

	if !meaningfulChange {
		return
	}
	evType := EventDiscovered
	if existed {
		evType = EventUpdated
	}
	emitEvent(listeners, RegistryEvent{Type: evType, Device: snap})
}

// MarkMDNSGoodbye removes mDNS availability immediately upon receiving TTL=0 goodbye.
func (r *Registry) MarkMDNSGoodbye(deviceID string) {
	r.mu.Lock()
	rec, ok := r.devices[deviceID]
	if !ok {
		r.mu.Unlock()
		return
	}
	rec.Sources = removeSource(rec.Sources, SourceMDNS)
	rec.Endpoints = nil
	rec.LastSeenMDNS = time.Time{}

	var ev RegistryEvent
	if len(rec.Sources) == 0 {
		rec.State = StateUnavailable
		delete(r.devices, deviceID)
		ev = RegistryEvent{Type: EventLost, Device: rec.clone()}
	} else {
		rec.State = StateDiscovering
		ev = RegistryEvent{Type: EventUpdated, Device: rec.clone()}
	}
	listeners := slices.Clone(r.listeners)
	r.mu.Unlock()
	emitEvent(listeners, ev)
}

// Sweep expires stale BLE and mDNS sightings.
func (r *Registry) Sweep() {
	now := r.nowFn()
	var events []RegistryEvent

	r.mu.Lock()
	for key, rec := range r.devices {
		changed := false
		if hasSource(rec.Sources, SourceBLE) && now.Sub(rec.LastSeenBLE) > bleExpireAfter {
			rec.Sources = removeSource(rec.Sources, SourceBLE)
			changed = true
		}
		if hasSource(rec.Sources, SourceMDNS) && now.Sub(rec.LastSeenMDNS) > mdnsDefaultTTL {
			rec.Sources = removeSource(rec.Sources, SourceMDNS)
			rec.Endpoints = nil
			changed = true
		}
		if !changed {
			continue
		}
		if len(rec.Sources) == 0 {
			rec.State = StateUnavailable
			delete(r.devices, key)
			events = append(events, RegistryEvent{Type: EventLost, Device: rec.clone()})
		} else {
			if len(rec.Endpoints) == 0 {
				rec.State = StateDiscovering
			}
			events = append(events, RegistryEvent{Type: EventUpdated, Device: rec.clone()})
		}
	}
	listeners := slices.Clone(r.listeners)
	r.mu.Unlock()

	for _, ev := range events {
		emitEvent(listeners, ev)
	}
}

// List returns a deterministic snapshot of known devices sorted by Name then DeviceID.
func (r *Registry) List() []DeviceRecord {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]DeviceRecord, 0, len(r.devices))
	for _, rec := range r.devices {
		out = append(out, rec.clone())
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].DeviceID < out[j].DeviceID
	})
	return out
}

func (rec *DeviceRecord) clone() DeviceRecord {
	cp := *rec
	cp.Capabilities = append([]string(nil), rec.Capabilities...)
	cp.Endpoints = append([]Endpoint(nil), rec.Endpoints...)
	cp.Sources = append([]DiscoverySource(nil), rec.Sources...)
	return cp
}

func tagFromDeviceID(deviceID string) ([4]byte, bool) {
	var tag [4]byte
	raw, err := base64.RawURLEncoding.DecodeString(deviceID)
	if err != nil || len(raw) < 4 {
		return tag, false
	}
	copy(tag[:], raw[:4])
	return tag, true
}

func tagUint32(tag [4]byte) uint32 {
	return binary.BigEndian.Uint32(tag[:])
}

func tagHex(tag [4]byte) string {
	const hexChars = "0123456789abcdef"
	var out [8]byte
	for i, b := range tag {
		out[i*2] = hexChars[b>>4]
		out[i*2+1] = hexChars[b&0x0F]
	}
	return string(out[:])
}

func pendingBLEKey(tag [4]byte) string {
	return "ble:" + tagHex(tag)
}

func addSource(sources []DiscoverySource, src DiscoverySource) []DiscoverySource {
	if hasSource(sources, src) {
		return sources
	}
	return append(sources, src)
}

func removeSource(sources []DiscoverySource, src DiscoverySource) []DiscoverySource {
	out := sources[:0]
	for _, s := range sources {
		if s != src {
			out = append(out, s)
		}
	}
	return out
}

func hasSource(sources []DiscoverySource, src DiscoverySource) bool {
	for _, s := range sources {
		if s == src {
			return true
		}
	}
	return false
}

func mergeEndpoints(existing []Endpoint, ips []net.IP, port int) []Endpoint {
	seen := make(map[string]struct{}, len(existing)+len(ips))
	var out []Endpoint
	for _, ep := range existing {
		k := ep.IP
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			out = append(out, ep)
		}
	}
	for _, ip := range ips {
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
			continue
		}
		if ip.To4() == nil && ip.IsLinkLocalUnicast() {
			continue // Un-zoned link-local IPv6 cannot be dialed directly without interface scope
		}
		s := ip.String()
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, Endpoint{IP: s, Port: port})
		}
	}
	return out
}

func emitEvent(listeners []func(RegistryEvent), ev RegistryEvent) {
	for _, fn := range listeners {
		fn(ev)
	}
}
