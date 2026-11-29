package security

import (
	"crypto/ecdsa"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"dropzone/core/identity"
	"dropzone/core/protocol"
)

const (
	ExporterLabel  = "EXPORTER-DropZone-Auth-v1"
	NonceReplayTTL = 5 * time.Minute
)

// PeerSession represents a mutually authenticated TLS 1.3 + DropZone HELLO session.
type PeerSession struct {
	Conn            *tls.Conn
	PeerDeviceID    string
	PeerFingerprint string
	PeerName        string
	PeerType        string
	PeerOS          string
	SelectedVersion int
	Capabilities    []string
}

// LocalDeviceInfo describes the local endpoint during session negotiation.
type LocalDeviceInfo struct {
	DeviceName   string
	DeviceType   string
	OS           string
	Capabilities []string
}

// ReplayCache tracks recent (device_id, nonce) pairs to block HELLO replay attempts.
type ReplayCache struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func NewReplayCache() *ReplayCache {
	return &ReplayCache{seen: make(map[string]time.Time)}
}

func (rc *ReplayCache) CheckAndAdd(deviceID, nonce string, now time.Time) bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	for k, exp := range rc.seen {
		if now.After(exp) {
			delete(rc.seen, k)
		}
	}
	key := deviceID + ":" + nonce
	if _, exists := rc.seen[key]; exists {
		return false
	}
	rc.seen[key] = now.Add(NonceReplayTTL)
	return true
}

// ServerTLSConfig returns a mutual TLS 1.3 server configuration verifying peer certificate ownership.
func ServerTLSConfig(id *identity.Identity) *tls.Config {
	cert := tls.Certificate{
		Certificate: [][]byte{id.CertDER},
		PrivateKey:  id.PrivateKey,
		Leaf:        id.Certificate,
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		MaxVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		ClientAuth:   tls.RequireAnyClientCert,
		NextProtos:   []string{protocol.ALPN},
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			_, _, err := extractPeerIdentity(rawCerts)
			return err
		},
	}
}

// ClientTLSConfig returns a mutual TLS 1.3 client configuration, optionally pinning expectedDeviceID.
func ClientTLSConfig(id *identity.Identity, expectedDeviceID string) *tls.Config {
	cert := tls.Certificate{
		Certificate: [][]byte{id.CertDER},
		PrivateKey:  id.PrivateKey,
		Leaf:        id.Certificate,
	}
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{cert},
		InsecureSkipVerify: true, // System CA store is intentionally bypassed; verified via VerifyPeerCertificate.
		NextProtos:         []string{protocol.ALPN},
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			peerID, _, err := extractPeerIdentity(rawCerts)
			if err != nil {
				return err
			}
			if expectedDeviceID != "" && peerID != expectedDeviceID {
				return fmt.Errorf("%s: expected device_id %s, got %s", protocol.ErrAuthFailed, expectedDeviceID, peerID)
			}
			return nil
		},
	}
}

// HandshakeInitiator performs TLS 1.3 handshake + HELLO/HELLO_ACK with RFC 8446 exporter or certsig binding.
func HandshakeInitiator(rawConn net.Conn, id *identity.Identity, local LocalDeviceInfo, expectedDeviceID string, peerCapabilities []string, timeout time.Duration) (*PeerSession, error) {
	if err := rawConn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return nil, err
	}
	defer func() { _ = rawConn.SetDeadline(time.Time{}) }()

	tlsConn := tls.Client(rawConn, ClientTLSConfig(id, expectedDeviceID))
	if err := tlsConn.Handshake(); err != nil {
		return nil, fmt.Errorf("%s: tls handshake: %w", protocol.ErrAuthFailed, err)
	}

	peerID, peerFP, err := verifiedPeerFromState(tlsConn.ConnectionState())
	if err != nil {
		_ = tlsConn.Close()
		return nil, err
	}

	nonce, err := randomNonceBase64()
	if err != nil {
		_ = tlsConn.Close()
		return nil, err
	}
	var binding string
	if len(peerCapabilities) == 0 || slices.Contains(peerCapabilities, "tls_exporter_v1") {
		binding, err = computeTLSBinding(tlsConn.ConnectionState(), "HELLO", id.DeviceID, nonce)
	} else {
		binding, err = computeCertSigBinding(tlsConn.ConnectionState(), id, "HELLO", id.DeviceID, nonce)
	}
	if err != nil {
		_ = tlsConn.Close()
		return nil, err
	}

	hello := protocol.HelloBody{
		MinVersion:   protocol.ProtocolMinVersion,
		MaxVersion:   protocol.ProtocolMaxVersion,
		DeviceID:     id.DeviceID,
		DeviceName:   local.DeviceName,
		DeviceType:   local.DeviceType,
		OS:           local.OS,
		Capabilities: local.Capabilities,
		Nonce:        nonce,
		TLSBinding:   binding,
	}
	if err := protocol.WriteControl(tlsConn, "HELLO", newMsgID(), hello); err != nil {
		_ = tlsConn.Close()
		return nil, err
	}

	env, err := protocol.ReadControl(tlsConn)
	if err != nil {
		_ = tlsConn.Close()
		return nil, err
	}
	if env.Type == "ERROR" {
		var errBody protocol.ErrorBody
		_ = decodeJSON(env.Body, &errBody)
		_ = tlsConn.Close()
		return nil, fmt.Errorf("%s: %s", errBody.Code, errBody.Message)
	}
	if env.Type != "HELLO_ACK" {
		_ = tlsConn.Close()
		return nil, fmt.Errorf("%s: expected HELLO_ACK, got %s", protocol.ErrMalformedFrame, env.Type)
	}

	var ack protocol.HelloAckBody
	if err := decodeJSON(env.Body, &ack); err != nil {
		_ = tlsConn.Close()
		return nil, fmt.Errorf("%s: invalid HELLO_ACK: %w", protocol.ErrMalformedFrame, err)
	}
	if ack.DeviceID != peerID {
		_ = tlsConn.Close()
		return nil, fmt.Errorf("%s: HELLO_ACK device_id mismatch", protocol.ErrAuthFailed)
	}
	if err := verifyTLSBinding(tlsConn.ConnectionState(), id.CertDER, "HELLO_ACK", ack.DeviceID, ack.Nonce, ack.TLSBinding); err != nil {
		_ = tlsConn.Close()
		return nil, err
	}
	if _, err := protocol.NegotiateVersion(protocol.ProtocolMinVersion, protocol.ProtocolMaxVersion, ack.SelectedVersion, ack.SelectedVersion); err != nil {
		_ = tlsConn.Close()
		return nil, err
	}

	return &PeerSession{
		Conn:            tlsConn,
		PeerDeviceID:    peerID,
		PeerFingerprint: peerFP,
		PeerName:        ack.DeviceName,
		PeerType:        ack.DeviceType,
		PeerOS:          ack.OS,
		SelectedVersion: ack.SelectedVersion,
		Capabilities:    ack.Capabilities,
	}, nil
}

// HandshakeResponder completes inbound mutual TLS 1.3 + HELLO/HELLO_ACK validation.
func HandshakeResponder(rawConn net.Conn, id *identity.Identity, local LocalDeviceInfo, replay *ReplayCache, timeout time.Duration) (*PeerSession, error) {
	if err := rawConn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return nil, err
	}
	defer func() { _ = rawConn.SetDeadline(time.Time{}) }()

	tlsConn := tls.Server(rawConn, ServerTLSConfig(id))
	if err := tlsConn.Handshake(); err != nil {
		return nil, fmt.Errorf("%s: tls handshake: %w", protocol.ErrAuthFailed, err)
	}

	peerID, peerFP, err := verifiedPeerFromState(tlsConn.ConnectionState())
	if err != nil {
		_ = tlsConn.Close()
		return nil, err
	}

	env, err := protocol.ReadControl(tlsConn)
	if err != nil {
		_ = tlsConn.Close()
		return nil, err
	}
	if env.Type != "HELLO" {
		_ = sendFatalError(tlsConn, protocol.ErrMalformedFrame, "expected HELLO")
		_ = tlsConn.Close()
		return nil, fmt.Errorf("%s: expected HELLO, got %s", protocol.ErrMalformedFrame, env.Type)
	}

	var hello protocol.HelloBody
	if err := decodeJSON(env.Body, &hello); err != nil {
		_ = sendFatalError(tlsConn, protocol.ErrMalformedFrame, "malformed HELLO payload")
		_ = tlsConn.Close()
		return nil, err
	}
	if hello.DeviceID != peerID {
		_ = sendFatalError(tlsConn, protocol.ErrAuthFailed, "device_id does not match TLS certificate")
		_ = tlsConn.Close()
		return nil, fmt.Errorf("%s: HELLO device_id mismatch", protocol.ErrAuthFailed)
	}
	if replay != nil && !replay.CheckAndAdd(peerID, hello.Nonce, time.Now()) {
		_ = sendFatalError(tlsConn, protocol.ErrAuthFailed, "replayed HELLO nonce")
		_ = tlsConn.Close()
		return nil, fmt.Errorf("%s: replayed nonce", protocol.ErrAuthFailed)
	}
	if err := verifyTLSBinding(tlsConn.ConnectionState(), id.CertDER, "HELLO", hello.DeviceID, hello.Nonce, hello.TLSBinding); err != nil {
		_ = sendFatalError(tlsConn, protocol.ErrAuthFailed, "invalid TLS channel binding")
		_ = tlsConn.Close()
		return nil, err
	}

	selectedVer, err := protocol.NegotiateVersion(hello.MinVersion, hello.MaxVersion, protocol.ProtocolMinVersion, protocol.ProtocolMaxVersion)
	if err != nil {
		_ = sendFatalError(tlsConn, protocol.ErrUnsupportedVersion, err.Error())
		_ = tlsConn.Close()
		return nil, err
	}

	ackNonce, err := randomNonceBase64()
	if err != nil {
		_ = tlsConn.Close()
		return nil, err
	}
	var ackBinding string
	if slices.Contains(hello.Capabilities, "tls_exporter_v1") && !strings.HasPrefix(hello.TLSBinding, "certsig:") {
		ackBinding, err = computeTLSBinding(tlsConn.ConnectionState(), "HELLO_ACK", id.DeviceID, ackNonce)
	} else {
		ackBinding, err = computeCertSigBinding(tlsConn.ConnectionState(), id, "HELLO_ACK", id.DeviceID, ackNonce)
	}
	if err != nil {
		_ = tlsConn.Close()
		return nil, err
	}
	negotiatedCaps := protocol.IntersectCapabilities(hello.Capabilities, local.Capabilities)

	ack := protocol.HelloAckBody{
		SelectedVersion: selectedVer,
		DeviceID:        id.DeviceID,
		DeviceName:      local.DeviceName,
		DeviceType:      local.DeviceType,
		OS:              local.OS,
		Capabilities:    negotiatedCaps,
		Nonce:           ackNonce,
		TLSBinding:      ackBinding,
		Status:          "ok",
	}
	if err := protocol.WriteControl(tlsConn, "HELLO_ACK", newMsgID(), ack); err != nil {
		_ = tlsConn.Close()
		return nil, err
	}

	return &PeerSession{
		Conn:            tlsConn,
		PeerDeviceID:    peerID,
		PeerFingerprint: peerFP,
		PeerName:        hello.DeviceName,
		PeerType:        hello.DeviceType,
		PeerOS:          hello.OS,
		SelectedVersion: selectedVer,
		Capabilities:    negotiatedCaps,
	}, nil
}

func extractPeerIdentity(rawCerts [][]byte) (string, string, error) {
	if len(rawCerts) == 0 {
		return "", "", fmt.Errorf("%s: missing peer certificate", protocol.ErrAuthFailed)
	}
	cert, err := x509.ParseCertificate(rawCerts[0])
	if err != nil {
		return "", "", fmt.Errorf("%s: parse peer certificate: %w", protocol.ErrAuthFailed, err)
	}
	if err := cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature); err != nil {
		return "", "", fmt.Errorf("%s: invalid certificate self-signature: %w", protocol.ErrAuthFailed, err)
	}
	id, _, fp, err := identity.DeriveDeviceID(cert.PublicKey)
	if err != nil {
		return "", "", fmt.Errorf("%s: derive peer id: %w", protocol.ErrAuthFailed, err)
	}
	return id, fp, nil
}

func verifiedPeerFromState(state tls.ConnectionState) (string, string, error) {
	if len(state.PeerCertificates) == 0 {
		return "", "", fmt.Errorf("%s: no verified peer certificates", protocol.ErrAuthFailed)
	}
	id, _, fp, err := identity.DeriveDeviceID(state.PeerCertificates[0].PublicKey)
	if err != nil {
		return "", "", err
	}
	return id, fp, nil
}

func computeTLSBinding(state tls.ConnectionState, labelPrefix, deviceID, nonce string) (string, error) {
	secret, err := state.ExportKeyingMaterial(ExporterLabel, nil, 32)
	if err != nil {
		return "", fmt.Errorf("%s: tls exporter: %w", protocol.ErrAuthFailed, err)
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(labelPrefix))
	mac.Write([]byte("|"))
	mac.Write([]byte(deviceID))
	mac.Write([]byte("|"))
	mac.Write([]byte(nonce))
	return "exporter:" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func computeCertSigBinding(state tls.ConnectionState, id *identity.Identity, labelPrefix, deviceID, nonce string) (string, error) {
	if len(state.PeerCertificates) == 0 || len(id.CertDER) == 0 {
		return "", fmt.Errorf("%s: missing certificates for certsig binding", protocol.ErrAuthFailed)
	}
	localSum := sha256.Sum256(id.CertDER)
	peerSum := sha256.Sum256(state.PeerCertificates[0].Raw)
	msg := fmt.Sprintf("DROPZONE-CERTBIND-V1|%s|%x|%x|%s|%s",
		labelPrefix, localSum, peerSum, deviceID, nonce)
	digest := sha256.Sum256([]byte(msg))
	sig, err := ecdsa.SignASN1(rand.Reader, id.PrivateKey, digest[:])
	if err != nil {
		return "", fmt.Errorf("%s: sign certsig: %w", protocol.ErrAuthFailed, err)
	}
	return "certsig:" + base64.RawURLEncoding.EncodeToString(sig), nil
}

func verifyTLSBinding(state tls.ConnectionState, localCertDER []byte, labelPrefix, deviceID, nonce, provided string) error {
	if sigB64, ok := strings.CutPrefix(provided, "certsig:"); ok {
		return verifyCertSigBinding(state, localCertDER, labelPrefix, deviceID, nonce, sigB64)
	}
	trimmed := strings.TrimPrefix(provided, "exporter:")
	expected, err := computeTLSBinding(state, labelPrefix, deviceID, nonce)
	if err != nil {
		return err
	}
	expectedRaw := strings.TrimPrefix(expected, "exporter:")
	if !hmac.Equal([]byte(expectedRaw), []byte(trimmed)) {
		return fmt.Errorf("%s: tls channel binding mismatch", protocol.ErrAuthFailed)
	}
	return nil
}

func verifyCertSigBinding(state tls.ConnectionState, localCertDER []byte, labelPrefix, deviceID, nonce, sigB64 string) error {
	if len(state.PeerCertificates) == 0 || len(localCertDER) == 0 {
		return fmt.Errorf("%s: missing certificates for certsig binding", protocol.ErrAuthFailed)
	}
	peerCert := state.PeerCertificates[0]
	peerSum := sha256.Sum256(peerCert.Raw)
	localSum := sha256.Sum256(localCertDER)

	msg := fmt.Sprintf("DROPZONE-CERTBIND-V1|%s|%x|%x|%s|%s",
		labelPrefix, peerSum, localSum, deviceID, nonce)
	digest := sha256.Sum256([]byte(msg))

	sig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return fmt.Errorf("%s: decode certsig: %w", protocol.ErrAuthFailed, err)
	}
	pub, ok := peerCert.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return fmt.Errorf("%s: peer public key is not ECDSA", protocol.ErrAuthFailed)
	}
	if !ecdsa.VerifyASN1(pub, digest[:], sig) {
		return fmt.Errorf("%s: invalid certsig channel binding signature", protocol.ErrAuthFailed)
	}
	return nil
}

func randomNonceBase64() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf[:]), nil
}

func newMsgID() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16])
}

func decodeJSON(raw json.RawMessage, dst any) error {
	return json.Unmarshal(raw, dst)
}

func sendFatalError(conn *tls.Conn, code protocol.ErrorCode, msg string) error {
	return protocol.WriteControl(conn, "ERROR", newMsgID(), protocol.ErrorBody{
		Code:    code,
		Message: msg,
		Fatal:   true,
	})
}
