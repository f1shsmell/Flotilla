package relayagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"
)

// The LAN lane is the direct path: the agent listens on the machine's private
// addresses and a phone on the same network dials one, runs the same E2E
// handshake the relay tunnel carries, and bridges to the same daemon. The
// lane changes the path, never the protocol — the code is the credential on
// both, and a listener bound wider than the machine's own private addresses
// would offer the bridge to the whole internet.

// ErrNoPrivateAddress reports a machine with no private address to listen on:
// a host with loopback alone has no LAN to serve.
var ErrNoPrivateAddress = errors.New("relayagent: no private address to listen on")

// isPrivate reports whether ip is one of the addresses the LAN lane may bind:
// RFC 1918 private space, an IPv6 unique-local or link-local address. Loopback
// is excluded — a phone cannot reach it — and so is everything public: a
// listener on a public interface would answer strangers.
func isPrivate(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsUnspecified() {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4[0] == 10 ||
			(ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31) ||
			(ip4[0] == 192 && ip4[1] == 168)
	}
	return ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// privateAddresses enumerates the machine's own private addresses, one per
// interface. A dial to any of them reaches this machine from the same
// network, which is the whole lane.
func privateAddresses() ([]string, error) {
	var out []string
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("enumerate the interfaces: %w", err)
	}
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		if isPrivate(ipNet.IP) {
			out = append(out, ipNet.IP.String())
		}
	}
	if len(out) == 0 {
		return nil, ErrNoPrivateAddress
	}
	return out, nil
}

// lanListener is one E2E end on one private address. A phone dials, sends its
// hello, and the same responder session the relay tunnel uses takes over —
// the plaintext is the daemon's wire, exactly as on the relay lane.
type lanListener struct {
	l     net.Listener
	code  string
	dial  DaemonConnector
	close chan struct{}
}

// ListenLAN opens the LAN lane on every private address this machine holds.
// The credential is the paired device's code, checked by the handshake's
// confirmations: a stranger without the code cannot complete the exchange,
// and the session dies on the first failed confirm — no plaintext fallback
// exists to fall back to.
func ListenLAN(code string, dial DaemonConnector) (*lanListener, error) {
	addrs, err := privateAddresses()
	if err != nil {
		return nil, err
	}

	// One listener per address, all carrying the same session machinery. The
	// port is the operating system's on each; the pair a phone needs is
	// reported by Addr.
	var first net.Listener
	for _, addr := range addrs {
		var lc net.ListenConfig
		l, err := lc.Listen(context.Background(), "tcp", net.JoinHostPort(addr, "0"))
		if err != nil {
			continue
		}
		if first == nil {
			first = l
		}
		go serveLAN(l, code, dial)
	}
	if first == nil {
		return nil, fmt.Errorf("%w: every private bind failed", ErrNoPrivateAddress)
	}
	return &lanListener{l: first, code: code, dial: dial, close: make(chan struct{})}, nil
}

// Addr is the first private endpoint the lane listens on, host:port — the
// candidate a pairing display carries for a phone on the same network.
func (l *lanListener) Addr() string {
	return l.l.Addr().String()
}

// Close ends the lane. The riding sessions die with their sockets.
func (l *lanListener) Close() {
	select {
	case <-l.close:
	default:
		close(l.close)
	}
	_ = l.l.Close()
}

func serveLAN(l net.Listener, code string, dial DaemonConnector) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go serveLANConn(conn, code, dial)
	}
}

// serveLANConn runs one phone's session over one raw socket: text = handshake,
// bytes = sealed frames — the same transport contract the relay tunnel's
// wmsg wrapper implements on the other lane.
func serveLANConn(conn net.Conn, code string, dial DaemonConnector) {
	defer func() { _ = conn.Close() }()

	daemon, err := dial(context.Background())
	if err != nil {
		return
	}
	laneReady := make(chan struct{})
	session := NewSession(RoleResponder, code,
		func(text string, wire []byte) {
			if text != "" {
				_, _ = conn.Write([]byte(text))
				return
			}
			_, _ = conn.Write(wire)
		},
		func(frame []byte) {
			if err := daemon.SendControl(frame); err != nil {
				_ = conn.Close()
			}
		},
		func(string) { _ = conn.Close() },
	)
	session.OnReady(func() { close(laneReady) })

	// The daemon's frames have no keys to travel under until the handshake
	// confirms, so the pump waits behind the ready gate — the same one the
	// relay tunnel's pump waits behind.
	go func() {
		select {
		case <-laneReady:
		case <-time.After(handshakeWait):
			_ = conn.Close()
			return
		}
		for {
			payload, err := daemon.RecvControl()
			if err != nil {
				daemon.Close()
				return
			}
			if err := session.SendFrame(payload); err != nil {
				_ = conn.Close()
				return
			}
		}
	}()

	buf := make([]byte, 4096)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			daemon.Close()
			return
		}
		chunk := append([]byte(nil), buf[:n]...)
		// A text handshake arrives as one read on both lanes in practice, but
		// the framing rule is content-based: a leading '{' that parses as a
		// handshake message is text, everything else is sealed bytes.
		if isHandshakeText(chunk) {
			session.OnMessage(string(chunk), nil)
		} else {
			session.OnMessage("", chunk)
		}
	}
}

// isHandshakeText reports whether a chunk reads as a handshake message: JSON
// text starting with the hello's shape. Sealed frames are opaque bytes whose
// first byte is the IV's zero — never a '{'.
func isHandshakeText(chunk []byte) bool {
	if len(chunk) == 0 || chunk[0] != '{' {
		return false
	}
	var probe struct {
		T string `json:"t"`
	}
	return json.Unmarshal(chunk, &probe) == nil && (probe.T == "hi" || probe.T == "ok" || probe.T == "err")
}
