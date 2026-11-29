package discovery

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"dropzone/core/protocol"
)

const (
	mdnsPort   = 5353
	mdnsIPv4   = "224.0.0.251"
	dnsTypeA   = 1
	dnsTypePTR = 12
	dnsTypeTXT = 16
	dnsTypeAAA = 28
	dnsTypeSRV = 33
	dnsClassIN = 1
	dnsFlush   = 0x8000
	dnsQU      = 0x8000
)

// LocalAnnouncement describes the local DropZone service announced via mDNS/DNS-SD.
type LocalAnnouncement struct {
	DeviceID     string
	ShortID      string
	Fingerprint  string
	DeviceName   string
	DeviceType   string
	OS           string
	Capabilities []string
	Port         int
	MinVersion   int
	MaxVersion   int
}

// MDNSService runs an RFC 6762/6763 responder and browser for _dropzone._tcp.local.
// It uses Go standard library sockets bound per active multicast LAN interface.
type MDNSService struct {
	local    LocalAnnouncement
	registry *Registry
	onLog    func(string)

	mu         sync.Mutex
	conns      []ifaceConn
	localIPs   []net.IP
	hostTarget string
}

type ifaceConn struct {
	iface net.Interface
	ip    net.IP
	conn  *net.UDPConn
}

func NewMDNSService(local LocalAnnouncement, registry *Registry, onLog func(string)) *MDNSService {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "dropzone-" + local.ShortID
	}
	host = sanitizeDNSLabel(host)
	return &MDNSService{
		local:      local,
		registry:   registry,
		onLog:      onLog,
		hostTarget: host + ".local.",
	}
}

func (m *MDNSService) instanceName() string {
	name := sanitizeDNSLabel(m.local.DeviceName)
	if name == "" {
		name = "DropZone"
	}
	return fmt.Sprintf("%s-%s.%s", name, m.local.ShortID, protocol.MDNSServiceType)
}

func (m *MDNSService) Run(ctx context.Context) error {
	if err := m.refreshInterfaces(ctx); err != nil {
		return err
	}

	m.announce(120)
	m.query()

	announceTicker := time.NewTicker(45 * time.Second)
	queryTicker := time.NewTicker(8 * time.Second)
	ifaceTicker := time.NewTicker(5 * time.Second)
	defer announceTicker.Stop()
	defer queryTicker.Stop()
	defer ifaceTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			m.announce(0) // RFC 6762 Goodbye
			m.closeConns()
			return nil
		case <-announceTicker.C:
			m.announce(120)
		case <-queryTicker.C:
			m.query()
		case <-ifaceTicker.C:
			if changed := m.syncInterfaces(ctx); changed {
				m.announce(120)
				m.query()
			}
		}
	}
}

func (m *MDNSService) syncInterfaces(ctx context.Context) bool {
	desired, ips := activeLANInterfaces()
	m.mu.Lock()
	same := len(desired) == len(m.conns)
	if same {
		for i := range desired {
			if desired[i].iface.Index != m.conns[i].iface.Index || !desired[i].ip.Equal(m.conns[i].ip) {
				same = false
				break
			}
		}
	}
	m.mu.Unlock()
	if same {
		return false
	}
	_ = ips
	_ = m.refreshInterfaces(ctx)
	return true
}

func (m *MDNSService) refreshInterfaces(ctx context.Context) error {
	desired, ips := activeLANInterfaces()
	mcastAddr := &net.UDPAddr{IP: net.ParseIP(mdnsIPv4), Port: mdnsPort}

	var opened []ifaceConn
	for _, d := range desired {
		ifi := d.iface
		conn, err := net.ListenMulticastUDP("udp4", &ifi, mcastAddr)
		if err != nil {
			m.logf("mdns: skip interface %s (%s): %v", ifi.Name, d.ip, err)
			continue
		}
		_ = conn.SetReadBuffer(1 << 20)
		ic := ifaceConn{iface: ifi, ip: d.ip, conn: conn}
		opened = append(opened, ic)
		go m.readLoop(ctx, ic)
	}

	m.mu.Lock()
	old := m.conns
	m.conns = opened
	m.localIPs = ips
	m.mu.Unlock()

	for _, c := range old {
		_ = c.conn.Close()
	}
	if len(opened) == 0 {
		return errors.New("mdns: no active multicast IPv4 interfaces available")
	}
	return nil
}

func (m *MDNSService) closeConns() {
	m.mu.Lock()
	conns := m.conns
	m.conns = nil
	m.mu.Unlock()
	for _, c := range conns {
		_ = c.conn.Close()
	}
}

func (m *MDNSService) readLoop(ctx context.Context, ic ifaceConn) {
	buf := make([]byte, 9000)
	for {
		n, _, err := ic.conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			return
		}
		pkt, err := parseDNSPacket(buf[:n])
		if err != nil {
			continue
		}
		if !pkt.isResponse {
			for _, q := range pkt.questions {
				if strings.EqualFold(q.name, protocol.MDNSServiceType) || strings.EqualFold(q.name, m.instanceName()) {
					m.announceOn(ic, 120)
					break
				}
			}
			continue
		}
		m.handleResponse(pkt)
	}
}

func (m *MDNSService) handleResponse(pkt dnsPacket) {
	allRecords := append([]dnsRR{}, pkt.answers...)
	allRecords = append(allRecords, pkt.additionals...)

	type srvInfo struct {
		target string
		port   int
		ttl    uint32
	}
	srvs := make(map[string]srvInfo)
	txts := make(map[string]map[string]string)
	hostIPs := make(map[string][]net.IP)
	ptrs := make(map[string]uint32)

	for _, rr := range allRecords {
		name := strings.ToLower(rr.name)
		switch rr.rtype {
		case dnsTypePTR:
			if strings.EqualFold(name, protocol.MDNSServiceType) && rr.ptrTarget != "" {
				ptrs[strings.ToLower(rr.ptrTarget)] = rr.ttl
			}
		case dnsTypeSRV:
			srvs[name] = srvInfo{target: strings.ToLower(rr.srvTarget), port: int(rr.srvPort), ttl: rr.ttl}
		case dnsTypeTXT:
			txts[name] = rr.txt
		case dnsTypeA, dnsTypeAAA:
			if rr.ip != nil {
				hostIPs[name] = append(hostIPs[name], rr.ip)
			}
		}
	}

	for inst, txt := range txts {
		id := txt["id"]
		if id == "" {
			continue
		}
		if ttl, hasPTR := ptrs[inst]; hasPTR && ttl == 0 {
			m.registry.MarkMDNSGoodbye(id)
			continue
		}
		srv, hasSRV := srvs[inst]
		if hasSRV && srv.ttl == 0 {
			m.registry.MarkMDNSGoodbye(id)
			continue
		}
		if !hasSRV || srv.port <= 0 {
			continue
		}
		ips := hostIPs[srv.target]
		if len(ips) == 0 {
			continue
		}

		minVer := parseIntDefault(txt["vmin"], 1)
		maxVer := parseIntDefault(txt["v"], 1)
		var caps []string
		if rawCaps := txt["caps"]; rawCaps != "" {
			for _, c := range strings.Split(rawCaps, ",") {
				c = strings.TrimSpace(c)
				if c != "" {
					caps = append(caps, c)
				}
			}
		}

		m.registry.UpsertMDNS(MDNSSighting{
			DeviceID:     id,
			Name:         txt["name"],
			DeviceType:   txt["type"],
			OS:           txt["os"],
			Fingerprint:  txt["fp"],
			MinVersion:   minVer,
			MaxVersion:   maxVer,
			Capabilities: caps,
			Port:         srv.port,
			IPs:          ips,
			TTL:          time.Duration(srv.ttl) * time.Second,
		})
	}
}

func (m *MDNSService) query() {
	pkt := buildPTRQuery(protocol.MDNSServiceType)
	mcastAddr := &net.UDPAddr{IP: net.ParseIP(mdnsIPv4), Port: mdnsPort}
	m.mu.Lock()
	conns := append([]ifaceConn(nil), m.conns...)
	m.mu.Unlock()
	for _, ic := range conns {
		_, _ = ic.conn.WriteToUDP(pkt, mcastAddr)
	}
}

func (m *MDNSService) announce(ttl uint32) {
	m.mu.Lock()
	conns := append([]ifaceConn(nil), m.conns...)
	m.mu.Unlock()
	for _, ic := range conns {
		m.announceOn(ic, ttl)
	}
}

func (m *MDNSService) announceOn(ic ifaceConn, ttl uint32) {
	pkt := m.buildAnnouncement(ic.ip, ttl)
	mcastAddr := &net.UDPAddr{IP: net.ParseIP(mdnsIPv4), Port: mdnsPort}
	_, _ = ic.conn.WriteToUDP(pkt, mcastAddr)
}

func (m *MDNSService) buildAnnouncement(ip net.IP, ttl uint32) []byte {
	inst := m.instanceName()
	txtPairs := []string{
		fmt.Sprintf("v=%d", m.local.MaxVersion),
		fmt.Sprintf("vmin=%d", m.local.MinVersion),
		"id=" + m.local.DeviceID,
		"name=" + truncateUTF8(m.local.DeviceName, 48),
		"type=" + m.local.DeviceType,
		"os=" + m.local.OS,
		"caps=" + strings.Join(m.local.Capabilities, ","),
		"fp=" + m.local.Fingerprint,
	}

	var buf bytes.Buffer
	// Header: ID=0, Flags=0x8400 (Response + Authoritative), QD=0, AN=4, NS=0, AR=0
	var hdr [12]byte
	binary.BigEndian.PutUint16(hdr[2:4], 0x8400)
	binary.BigEndian.PutUint16(hdr[6:8], 4)
	buf.Write(hdr[:])

	// 1. PTR: _dropzone._tcp.local. -> instance
	writePTRRecord(&buf, protocol.MDNSServiceType, inst, ttl)
	// 2. SRV: instance -> hostTarget:port
	writeSRVRecord(&buf, inst, m.hostTarget, uint16(m.local.Port), ttl)
	// 3. TXT: instance -> metadata
	writeTXTRecord(&buf, inst, txtPairs, ttl)
	// 4. A: hostTarget -> interface IPv4
	writeARecord(&buf, m.hostTarget, ip.To4(), ttl)

	return buf.Bytes()
}

func (m *MDNSService) logf(format string, args ...any) {
	if m.onLog != nil {
		m.onLog(fmt.Sprintf(format, args...))
	}
}

type dnsQuestion struct {
	name  string
	qtype uint16
}

type dnsRR struct {
	name      string
	rtype     uint16
	ttl       uint32
	ptrTarget string
	srvTarget string
	srvPort   uint16
	txt       map[string]string
	ip        net.IP
}

type dnsPacket struct {
	isResponse  bool
	questions   []dnsQuestion
	answers     []dnsRR
	additionals []dnsRR
}

func buildPTRQuery(service string) []byte {
	var buf bytes.Buffer
	var hdr [12]byte
	binary.BigEndian.PutUint16(hdr[4:6], 1) // QDCOUNT=1
	buf.Write(hdr[:])
	writeDNSName(&buf, service)
	var qtail [4]byte
	binary.BigEndian.PutUint16(qtail[0:2], dnsTypePTR)
	binary.BigEndian.PutUint16(qtail[2:4], dnsClassIN)
	buf.Write(qtail[:])
	return buf.Bytes()
}

func writePTRRecord(buf *bytes.Buffer, name, target string, ttl uint32) {
	writeDNSName(buf, name)
	var rdata bytes.Buffer
	writeDNSName(&rdata, target)
	writeRRHeader(buf, dnsTypePTR, dnsClassIN, ttl, uint16(rdata.Len()))
	buf.Write(rdata.Bytes())
}

func writeSRVRecord(buf *bytes.Buffer, name, target string, port uint16, ttl uint32) {
	writeDNSName(buf, name)
	var rdata bytes.Buffer
	var meta [6]byte
	binary.BigEndian.PutUint16(meta[4:6], port)
	rdata.Write(meta[:])
	writeDNSName(&rdata, target)
	writeRRHeader(buf, dnsTypeSRV, dnsClassIN|dnsFlush, ttl, uint16(rdata.Len()))
	buf.Write(rdata.Bytes())
}

func writeTXTRecord(buf *bytes.Buffer, name string, pairs []string, ttl uint32) {
	writeDNSName(buf, name)
	var rdata bytes.Buffer
	for _, p := range pairs {
		if len(p) > 255 {
			p = p[:255]
		}
		rdata.WriteByte(byte(len(p)))
		rdata.WriteString(p)
	}
	writeRRHeader(buf, dnsTypeTXT, dnsClassIN|dnsFlush, ttl, uint16(rdata.Len()))
	buf.Write(rdata.Bytes())
}

func writeARecord(buf *bytes.Buffer, name string, ip4 net.IP, ttl uint32) {
	if len(ip4) != 4 {
		return
	}
	writeDNSName(buf, name)
	writeRRHeader(buf, dnsTypeA, dnsClassIN|dnsFlush, ttl, 4)
	buf.Write(ip4)
}

func writeRRHeader(buf *bytes.Buffer, rtype, rclass uint16, ttl uint32, rdlen uint16) {
	var h [10]byte
	binary.BigEndian.PutUint16(h[0:2], rtype)
	binary.BigEndian.PutUint16(h[2:4], rclass)
	binary.BigEndian.PutUint32(h[4:8], ttl)
	binary.BigEndian.PutUint16(h[8:10], rdlen)
	buf.Write(h[:])
}

func writeDNSName(buf *bytes.Buffer, name string) {
	name = strings.TrimSuffix(name, ".")
	if name == "" {
		buf.WriteByte(0)
		return
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) > 63 {
			label = label[:63]
		}
		buf.WriteByte(byte(len(label)))
		buf.WriteString(label)
	}
	buf.WriteByte(0)
}

func parseDNSPacket(pkt []byte) (dnsPacket, error) {
	if len(pkt) < 12 {
		return dnsPacket{}, errors.New("short dns packet")
	}
	flags := binary.BigEndian.Uint16(pkt[2:4])
	qd := int(binary.BigEndian.Uint16(pkt[4:6]))
	an := int(binary.BigEndian.Uint16(pkt[6:8]))
	ns := int(binary.BigEndian.Uint16(pkt[8:10]))
	ar := int(binary.BigEndian.Uint16(pkt[10:12]))

	out := dnsPacket{isResponse: (flags & 0x8000) != 0}
	off := 12

	for i := 0; i < qd; i++ {
		name, next, err := readDNSName(pkt, off)
		if err != nil || next+4 > len(pkt) {
			return dnsPacket{}, errors.New("malformed question")
		}
		qtype := binary.BigEndian.Uint16(pkt[next : next+2])
		off = next + 4
		out.questions = append(out.questions, dnsQuestion{name: name, qtype: qtype})
	}

	readRRs := func(count int) ([]dnsRR, error) {
		var list []dnsRR
		for i := 0; i < count; i++ {
			name, next, err := readDNSName(pkt, off)
			if err != nil || next+10 > len(pkt) {
				return nil, errors.New("malformed rr")
			}
			rtype := binary.BigEndian.Uint16(pkt[next : next+2])
			ttl := binary.BigEndian.Uint32(pkt[next+4 : next+8])
			rdlen := int(binary.BigEndian.Uint16(pkt[next+8 : next+10]))
			rdataOff := next + 10
			if rdataOff+rdlen > len(pkt) {
				return nil, errors.New("truncated rdata")
			}
			rr := dnsRR{name: name, rtype: rtype, ttl: ttl}
			rdata := pkt[rdataOff : rdataOff+rdlen]
			switch rtype {
			case dnsTypePTR:
				if target, _, err := readDNSName(pkt, rdataOff); err == nil {
					rr.ptrTarget = target
				}
			case dnsTypeSRV:
				if len(rdata) >= 6 {
					rr.srvPort = binary.BigEndian.Uint16(rdata[4:6])
					if target, _, err := readDNSName(pkt, rdataOff+6); err == nil {
						rr.srvTarget = target
					}
				}
			case dnsTypeTXT:
				rr.txt = parseTXTRData(rdata)
			case dnsTypeA:
				if len(rdata) == 4 {
					rr.ip = net.IP(append([]byte(nil), rdata...))
				}
			case dnsTypeAAA:
				if len(rdata) == 16 {
					rr.ip = net.IP(append([]byte(nil), rdata...))
				}
			}
			list = append(list, rr)
			off = rdataOff + rdlen
		}
		return list, nil
	}

	var err error
	if out.answers, err = readRRs(an); err != nil {
		return dnsPacket{}, err
	}
	if _, err = readRRs(ns); err != nil {
		return dnsPacket{}, err
	}
	if out.additionals, err = readRRs(ar); err != nil {
		return dnsPacket{}, err
	}
	return out, nil
}

func readDNSName(pkt []byte, off int) (string, int, error) {
	var labels []string
	visited := 0
	origNext := -1
	cur := off
	for {
		if cur >= len(pkt) || visited > 64 {
			return "", 0, errors.New("invalid dns name")
		}
		visited++
		b := pkt[cur]
		if b == 0 {
			if origNext == -1 {
				origNext = cur + 1
			}
			break
		}
		if b&0xC0 == 0xC0 {
			if cur+1 >= len(pkt) {
				return "", 0, errors.New("truncated pointer")
			}
			ptr := int(binary.BigEndian.Uint16(pkt[cur:cur+2]) & 0x3FFF)
			if origNext == -1 {
				origNext = cur + 2
			}
			cur = ptr
			continue
		}
		l := int(b)
		if cur+1+l > len(pkt) {
			return "", 0, errors.New("truncated label")
		}
		labels = append(labels, string(pkt[cur+1:cur+1+l]))
		cur += 1 + l
	}
	return strings.Join(labels, ".") + ".", origNext, nil
}

func parseTXTRData(rdata []byte) map[string]string {
	out := make(map[string]string)
	for i := 0; i < len(rdata); {
		l := int(rdata[i])
		i++
		if i+l > len(rdata) {
			break
		}
		entry := string(rdata[i : i+l])
		i += l
		if k, v, ok := strings.Cut(entry, "="); ok {
			out[k] = v
		}
	}
	return out
}

// ActiveLANIPStrings returns non-loopback LAN IPv4 addresses currently up on multicast interfaces.
func ActiveLANIPStrings() []string {
	_, ips := activeLANInterfaces()
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out
}

func activeLANInterfaces() ([]ifaceConn, []net.IP) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, nil
	}
	var res []ifaceConn
	var ips []net.IP
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		lowerName := strings.ToLower(ifi.Name)
		if strings.Contains(lowerName, "vethernet") || strings.Contains(lowerName, "wsl") || strings.Contains(lowerName, "docker") || strings.Contains(lowerName, "loopback") {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			res = append(res, ifaceConn{iface: ifi, ip: ip4})
			ips = append(ips, ip4)
			break
		}
	}
	return res, ips
}

func sanitizeDNSLabel(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-':
			b.WriteRune(r)
		case r == ' ' || r == '_':
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && (s[maxBytes]&0xC0) == 0x80 {
		maxBytes--
	}
	return s[:maxBytes]
}

func parseIntDefault(s string, def int) int {
	if s == "" {
		return def
	}
	var val int
	for _, c := range s {
		if c < '0' || c > '9' {
			return def
		}
		val = val*10 + int(c-'0')
	}
	return val
}
