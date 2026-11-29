package ipc

import (
	"context"
	"fmt"
	"net"
	"strconv"
)

// A tcp address is how a client reaches a daemon on another machine: the SSH
// forward that carries it lands on a local loopback port, and everything above
// the transport — the handshake, the token, the frames — is exactly what a pipe
// serves. Only loopback is allowed, both directions: a forwarded port is a
// private bridge between two daemons that already trust each other by token,
// and a listener bound wider than that would offer the bridge to the whole
// network.

// TCP is the transport an SSH forward lands on: a loopback port that
// carries the far daemon's own handshake and token.
const TCP Transport = "tcp"

// loopback reports whether host is one of this machine's own loopback
// addresses. A literal is checked directly; a name is resolved, because
// "localhost" must not depend on how the resolver answers for the general case.
func loopback(host string) (bool, error) {
	switch host {
	case "127.0.0.1", "::1", "":
		return true, nil
	}
	if net.ParseIP(host) != nil {
		return false, nil
	}
	resolver := &net.Resolver{}
	ips, err := resolver.LookupIPAddr(context.Background(), host)
	if err != nil {
		return false, fmt.Errorf("resolve %q: %w", host, err)
	}
	for _, ip := range ips {
		if ip.IP.IsLoopback() {
			return true, nil
		}
	}
	return false, nil
}

// checkLoopback refuses an address whose host is not this machine's own. The
// error says what was refused rather than how to work around it: a wider bind
// is a decision for the person running the machine, not a flag for the caller.
func checkLoopback(hostport string) error {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		return fmt.Errorf("address %q is not host:port: %w", hostport, ErrProtocol)
	}
	if host == "" {
		// An empty host is every interface, which is exactly the bind the
		// boundary forbids.
		return fmt.Errorf("address %q binds every interface; only loopback is allowed: %w", hostport, ErrProtocol)
	}
	ok, err := loopback(host)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("address %q is not loopback; only 127.0.0.1 and ::1 are allowed: %w", hostport, ErrProtocol)
	}
	return nil
}

func listenTCP(addr Address) (Listener, error) {
	if err := checkLoopback(addr.Addr); err != nil {
		return nil, err
	}
	// The transport's own lifetime; callers that need a deadline own the dial,
	// not the listen.
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", addr.Addr)
	if err != nil {
		return nil, fmt.Errorf("listen on tcp %s: %w", addr.Addr, err)
	}
	return &tcpListener{Listener: l, addr: addr}, nil
}

func dialTCP(ctx context.Context, addr Address) (net.Conn, error) {
	if err := checkLoopback(addr.Addr); err != nil {
		return nil, err
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr.Addr)
	if err != nil {
		return nil, fmt.Errorf("dial tcp %s: %w", addr.Addr, err)
	}
	return conn, nil
}

type tcpListener struct {
	net.Listener
	addr Address
}

// Address reports the endpoint as bound, so a listener asked for port zero can
// tell its caller which port the operating system chose. The host part is
// normalised to 127.0.0.1: what a caller wrote may be "localhost" or ":0", but
// the address a client will dial is the loopback literal.
func (l *tcpListener) Address() Address {
	if tcp, ok := l.Addr().(*net.TCPAddr); ok {
		return Address{Channel: l.addr.Channel, Name: l.addr.Name, Kind: TCP, Addr: "127.0.0.1:" + strconv.Itoa(tcp.Port)}
	}
	return l.addr
}
