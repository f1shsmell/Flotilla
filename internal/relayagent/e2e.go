package relayagent

import (
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
)

// The E2E session is relay-e2e/v1, byte for byte what relay-kit's
// WebCrypto implementation produces: the transcript binds both raw public
// keys and both nonces into every derived key, the paired device's code is
// the HKDF salt, and the confirmations are what stop a relay — or any
// middlebox that can read the tunnel — from completing a handshake. The
// transport only ever carries handshake JSON strings and ciphertext bytes.

const (
	protocol    = "relay-e2e/v1"
	routingSalt = protocol + "/routing"
)

// ErrAuthFailed is the handshake's refusal: a confirm did not match, which is
// what a wrong code, a MITM, or a lying relay all look like.
var ErrAuthFailed = errors.New("relayagent: e2e auth failed")

// errReplay reports a frame whose counter arrived behind the highest seen:
// an honest peer cannot produce it, so the session dies.
var errReplay = errors.New("relayagent: e2e replay detected")

// RoutingToken derives the key a relay routes by, from a pairing code. The
// relay sees it and its hash; it never sees the code, and without the code
// nothing in the handshake can complete.
func RoutingToken(code string) string {
	out := hkdfSha256([]byte(routingSalt), []byte(code), nil, 16)
	return base64.RawURLEncoding.EncodeToString(out)
}

// TokenHash is the relay's room key: the routing token's SHA-256, hex.
func TokenHash(routingToken string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(routingToken)))
}

// Role is which side of the handshake this session speaks. The desktop agent
// answers phones; a test that drives both ends plays both roles.
type Role string

// The two sides of a handshake. The desktop agent answers phones, so its
// role is responder; a test driving both ends plays both.
const (
	RoleInitiator Role = "initiator"
	RoleResponder Role = "responder"
)

// Send carries one transport message out: text for a handshake message, wire
// bytes for a sealed frame. Exactly one of the two is non-empty.
type Send func(text string, wire []byte)

// FrameHandler receives one decrypted application frame.
type FrameHandler func(frame []byte)

// ReadyHandler fires once, when the handshake confirms.
type ReadyHandler func()

// Session is one E2E conversation. A failed session stays failed — a
// handshake that did not confirm is not retried on the same keys.
type Session struct {
	role    Role
	code    string
	send    Send
	onFrame FrameHandler
	onReady ReadyHandler
	onError func(message string)

	ready chan struct{}

	eph     *ecdh.PrivateKey
	myNonce [16]byte
	keys    sessionKeys
	sendStr *gcmStream
	recvStr *gcmStream
	state   string
}

type sessionKeys struct {
	c2s              []byte
	s2c              []byte
	confirmResponder []byte
	confirmInitiator []byte
}

// NewSession starts a session in one role. The initiator speaks first; the
// responder waits for the hello.
func NewSession(role Role, code string, send Send, onFrame FrameHandler, onError func(string)) *Session {
	s := &Session{
		role:    role,
		code:    code,
		send:    send,
		onFrame: onFrame,
		onError: onError,
		state:   "init",
		ready:   make(chan struct{}),
	}
	if _, err := rand.Read(s.myNonce[:]); err != nil {
		s.fail("nonce generation: " + err.Error())
	}
	return s
}

// Ready reports a confirmed session.
func (s *Session) Ready() bool { return s.state == "ready" }

// ReadyChan closes when the handshake confirms, which is what a caller waits
// on instead of polling.
func (s *Session) ReadyChan() <-chan struct{} { return s.ready }

// OnReady installs the ready callback. It must be called before the session
// can confirm — for a responder, before the first message arrives.
func (s *Session) OnReady(fn ReadyHandler) { s.onReady = fn }

// Start sends the hello, which is the initiator's first move. A responder
// calling it does nothing.
func (s *Session) Start() error {
	if s.role != RoleInitiator {
		return nil
	}
	eph, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("generate an ephemeral key: %w", err)
	}
	s.eph = eph
	s.state = "await-hi"
	s.send(helloJSON(eph.PublicKey().Bytes(), s.myNonce, ""), nil)
	return nil
}

// OnMessage feeds one transport message in. Text is handshake JSON; bytes
// are a sealed frame, which only a ready session can read.
func (s *Session) OnMessage(text string, wire []byte) {
	if s.state == "failed" {
		return
	}
	if err := s.consume(text, wire); err != nil {
		s.fail(err.Error())
	}
}

func (s *Session) consume(text string, wire []byte) error {
	if text != "" {
		return s.onHandshake(text)
	}
	if s.recvStr == nil {
		return errors.New("a sealed frame arrived before the session was ready")
	}
	plain, err := s.recvStr.open(wire)
	if err != nil {
		return err
	}
	s.onFrame(plain)
	return nil
}

// helloMsg is the hi both roles send; the responder's carries cr.
type helloMsg struct {
	T   string `json:"t"`
	EPK string `json:"epk"`
	N   string `json:"n"`
	CR  string `json:"cr,omitempty"`
}

// okMsg is the initiator's confirmation.
type okMsg struct {
	T  string `json:"t"`
	CI string `json:"ci"`
}

// errMsg is a refusal either side sends instead of continuing.
type errMsg struct {
	T       string `json:"t"`
	Message string `json:"message"`
}

func helloJSON(pub []byte, nonce [16]byte, confirm string) string {
	msg := helloMsg{T: "hi", EPK: base64.RawURLEncoding.EncodeToString(pub), N: base64.RawURLEncoding.EncodeToString(nonce[:])}
	if confirm != "" {
		msg.CR = confirm
	}
	return marshal(msg)
}

func okJSON(confirm []byte) string {
	return marshal(okMsg{T: "ok", CI: base64.RawURLEncoding.EncodeToString(confirm)})
}

func marshal(v any) string { payload, _ := json.Marshal(v); return string(payload) }

func (s *Session) onHandshake(text string) error {
	var header struct {
		T string `json:"t"`
	}
	if err := json.Unmarshal([]byte(text), &header); err != nil {
		return fmt.Errorf("decode the handshake: %w", err)
	}
	switch header.T {
	case "hi":
		var msg helloMsg
		if err := json.Unmarshal([]byte(text), &msg); err != nil {
			return fmt.Errorf("decode the hello: %w", err)
		}
		switch {
		case s.role == RoleResponder && s.state == "init":
			return s.answerHello(msg)
		case s.role == RoleInitiator && s.state == "await-hi":
			return s.checkConfirm(msg)
		default:
			return fmt.Errorf("a hello in state %q", s.state)
		}
	case "ok":
		var msg okMsg
		if err := json.Unmarshal([]byte(text), &msg); err != nil {
			return fmt.Errorf("decode the ok: %w", err)
		}
		if s.role != RoleResponder || s.state != "await-ok" {
			return fmt.Errorf("an ok in state %q", s.state)
		}
		return s.finishOK(msg.CI)
	case "err":
		var msg errMsg
		_ = json.Unmarshal([]byte(text), &msg)
		return fmt.Errorf("the peer refused the handshake: %s", msg.Message)
	default:
		return fmt.Errorf("unexpected %q in the handshake", header.T)
	}
}

// peerHello reads one hello's key material: an uncompressed P-256 point and a
// 16-byte nonce, anything else being a refusal.
func peerHello(msg helloMsg) ([]byte, []byte, error) {
	pub, err := base64.RawURLEncoding.DecodeString(msg.EPK)
	if err != nil || len(pub) != 65 || pub[0] != 0x04 {
		return nil, nil, fmt.Errorf("the peer's key is not a P-256 point: %w", ErrAuthFailed)
	}
	nonce, err := base64.RawURLEncoding.DecodeString(msg.N)
	if err != nil || len(nonce) != 16 {
		return nil, nil, fmt.Errorf("the peer's nonce is not 16 bytes: %w", ErrAuthFailed)
	}
	return pub, nonce, nil
}

// answerHello derives the keys and sends this side's hello with the
// responder's confirmation attached.
func (s *Session) answerHello(msg helloMsg) error {
	peerPub, peerNonce, err := peerHello(msg)
	if err != nil {
		return err
	}
	eph, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("generate an ephemeral key: %w", err)
	}
	s.eph = eph
	keys, err := deriveSessionKeys(eph, peerPub, s.code, peerPub, eph.PublicKey().Bytes(), peerNonce, s.myNonce[:])
	if err != nil {
		return err
	}
	s.keys = keys
	s.state = "await-ok"
	s.send(helloJSON(eph.PublicKey().Bytes(), s.myNonce, base64.RawURLEncoding.EncodeToString(keys.confirmResponder)), nil)
	return nil
}

// checkConfirm is the initiator's half: the responder's confirmation decides
// the handshake, in constant time.
func (s *Session) checkConfirm(msg helloMsg) error {
	peerPub, peerNonce, err := peerHello(msg)
	if err != nil {
		return err
	}
	keys, err := deriveSessionKeys(s.eph, peerPub, s.code, s.eph.PublicKey().Bytes(), peerPub, s.myNonce[:], peerNonce)
	if err != nil {
		return err
	}
	s.keys = keys

	cr, err := base64.RawURLEncoding.DecodeString(msg.CR)
	if err != nil || subtle.ConstantTimeCompare(cr, keys.confirmResponder) != 1 {
		// The refusal travels: a peer left waiting on an ok that never comes
		// would hang instead of failing with the rest of the session.
		s.send(marshal(errMsg{T: "err", Message: "auth-failed"}), nil)
		return ErrAuthFailed
	}
	s.becomeReady(RoleInitiator)
	s.send(okJSON(keys.confirmInitiator), nil)
	return nil
}

// finishOK completes the responder's side once the initiator's confirmation
// matches.
func (s *Session) finishOK(ciText string) error {
	ci, err := base64.RawURLEncoding.DecodeString(ciText)
	if err != nil || subtle.ConstantTimeCompare(ci, s.keys.confirmInitiator) != 1 {
		s.send(marshal(errMsg{T: "err", Message: "auth-failed"}), nil)
		return ErrAuthFailed
	}
	s.becomeReady(RoleResponder)
	return nil
}

// SendFrame seals one application frame. A session that is not ready carries
// nothing: callers wait for the ready signal, which is what keeps order
// without an outbox the handshake cannot explain.
func (s *Session) SendFrame(frame []byte) error {
	if s.state != "ready" || s.sendStr == nil {
		return errors.New("the session is not ready to carry frames")
	}
	wire, err := s.sendStr.seal(frame)
	if err != nil {
		return err
	}
	s.send("", wire)
	return nil
}

func (s *Session) becomeReady(role Role) {
	s.sendStr = newGcmStream(pickKey(s.keys, role, true))
	s.recvStr = newGcmStream(pickKey(s.keys, role, false))
	s.state = "ready"
	if s.onReady != nil {
		s.onReady()
	}
	close(s.ready)
}

func pickKey(keys sessionKeys, role Role, sending bool) []byte {
	if role == RoleInitiator {
		if sending {
			return keys.c2s
		}
		return keys.s2c
	}
	if sending {
		return keys.s2c
	}
	return keys.c2s
}

func (s *Session) fail(message string) {
	if s.state == "failed" {
		return
	}
	s.state = "failed"
	if s.onError != nil {
		s.onError(message)
	}
}

// deriveSessionKeys is the schedule both ends compute: the shared point, the
// transcript hashed over protocol, both raw public keys and both nonces, and
// one HKDF per key with the paired code as salt.
func deriveSessionKeys(priv *ecdh.PrivateKey, peerPub []byte, code string, initiatorPub, responderPub, initiatorNonce, responderNonce []byte) (sessionKeys, error) {
	peer, err := ecdh.P256().NewPublicKey(peerPub)
	if err != nil {
		return sessionKeys{}, fmt.Errorf("the peer's key does not parse: %w", ErrAuthFailed)
	}
	shared, err := priv.ECDH(peer)
	if err != nil {
		return sessionKeys{}, fmt.Errorf("the shared point failed: %w", ErrAuthFailed)
	}
	transcript := sha256.Sum256(concat([]byte(protocol), initiatorPub, responderPub, initiatorNonce, responderNonce))
	salt := []byte(code)
	return sessionKeys{
		c2s:              hkdfSha256(salt, shared, concat([]byte("c2s|"), transcript[:]), 32),
		s2c:              hkdfSha256(salt, shared, concat([]byte("s2c|"), transcript[:]), 32),
		confirmResponder: hkdfSha256(salt, shared, concat([]byte("confirm-r|"), transcript[:]), 32),
		confirmInitiator: hkdfSha256(salt, shared, concat([]byte("confirm-i|"), transcript[:]), 32),
	}, nil
}

func concat(parts ...[]byte) []byte {
	total := 0
	for _, p := range parts {
		total += len(p)
	}
	out := make([]byte, 0, total)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// gcmStream is one direction's AES-256-GCM, IV = four zero bytes plus a
// strictly increasing uint64 counter. The receiver rejects counters that did
// not go forward, which is the replay defence — and it invalidates the whole
// session, because a duplicating middlebox is not a peer to negotiate with.
type gcmStream struct {
	aead     gcmCipher
	counter  uint64
	lastSeen uint64
	started  bool
}

func newGcmStream(key []byte) *gcmStream { return &gcmStream{aead: newGCM(key)} }

func (g *gcmStream) seal(plain []byte) ([]byte, error) {
	var iv [12]byte
	binary.BigEndian.PutUint64(iv[4:], g.counter)
	g.counter++
	sealed, err := g.aead.seal(iv[:], plain)
	if err != nil {
		return nil, err
	}
	// The wire is IV || ciphertext: the receiver reads the counter out of the
	// frame, which is what makes the replay check possible at all.
	return append(iv[:], sealed...), nil
}

func (g *gcmStream) open(wire []byte) ([]byte, error) {
	if len(wire) < 12 {
		return nil, errors.New("e2e frame too short")
	}
	counter := binary.BigEndian.Uint64(wire[4:12])
	if g.started && counter <= g.lastSeen {
		return nil, errReplay
	}
	plain, err := g.aead.open(wire[:12], wire[12:])
	if err != nil {
		return nil, err
	}
	g.lastSeen = counter
	g.started = true
	return plain, nil
}

// privP256 builds a fixed private key from its scalar, which is how a test
// reconstructs one end of a committed vector. Production generates keys; only
// a derivation check replays one.
func privP256(scalar []byte) (*ecdh.PrivateKey, error) {
	priv, err := ecdh.P256().NewPrivateKey(scalar)
	if err != nil {
		return nil, fmt.Errorf("build the scalar: %w", err)
	}
	return priv, nil
}
