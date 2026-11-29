package ipc

import (
	"context"
	"net"
	"path/filepath"
)

// Kind names the transport an address dials. The empty value is the platform's
// native one — a named pipe on Windows, a unix socket elsewhere — and is what
// every local caller uses without naming it. TCP exists for the remote tier:
// an SSH forward lands on a local loopback port and is dialed with the same
// handshake and token as any pipe, so "another machine" changes the address,
// never the protocol. A transport answers how a connection is built; the
// capability gate answers what crosses one, so no capability names a transport.
type Transport string

// Address names one IPC endpoint. Each channel owns its endpoints, so a preview
// install never shares a pipe with a stable one.
type Address struct {
	Channel string
	Name    string
	// Kind selects the transport; empty means the platform's native one.
	Kind Transport
	// Addr is host:port for a tcp address, and is ignored otherwise. Only the
	// machine's loopback is accepted, on both listen and dial: a forwarded port
	// is a private bridge, and the token is its only gate.
	Addr string
}

// String renders the address for logs: the pipe path on Windows, a synthetic
// "unix:" reference elsewhere, and the loopback hostport for tcp.
func (a Address) String() string {
	if a.Kind == kindTCP {
		return "tcp:" + a.Channel + "/" + a.Addr
	}
	return platformAddr(a)
}

// SocketPath is where a Unix transport puts the endpoint. It is empty on
// Windows, where the pipe namespace carries the name instead.
func (a Address) SocketPath(dir string) string {
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "ipc", a.Channel+"-"+a.Name+".sock")
}

// Listener accepts IPC connections for one address.
type Listener interface {
	// Accept blocks until a peer connects.
	Accept() (net.Conn, error)
	// Close stops accepting. Connections already accepted are unaffected.
	Close() error
	// Address is the endpoint this listener owns.
	Address() Address
}

// Listen starts accepting on addr. dir holds the socket file on Unix and is
// ignored on Windows and by tcp.
func Listen(addr Address, dir string) (Listener, error) {
	if addr.Kind == kindTCP {
		return listenTCP(addr)
	}
	return listen(addr, dir)
}

// DialConn connects to addr and returns the bare transport. Callers that want
// the authenticated, framed connection use Dial; this is for the listener side
// and for tests.
func DialConn(ctx context.Context, addr Address, dir string) (net.Conn, error) {
	if addr.Kind == kindTCP {
		return dialTCP(ctx, addr)
	}
	return dial(ctx, addr, dir)
}
