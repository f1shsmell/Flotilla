package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestATCPListenerReportsThePortTheOSChose pins port-zero: the caller that
// binds 127.0.0.1:0 — an SSH forward's local end does exactly that — learns
// the real port from Address, as a loopback literal.
func TestATCPListenerReportsThePortTheOSChose(t *testing.T) {
	l, err := Listen(Address{Channel: "test", Kind: kindTCP, Addr: "127.0.0.1:0"}, "")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = l.Close() }()

	got := l.Address()
	if got.Kind != kindTCP || !strings.HasPrefix(got.Addr, "127.0.0.1:") {
		t.Fatalf("address = %+v, want a 127.0.0.1 hostport", got)
	}
	if got.Addr == "127.0.0.1:0" {
		t.Fatal("the OS-assigned port was not reported")
	}
	if _, _, err := splitHostPort(got.Addr); err != nil {
		t.Fatalf("address %q is not host:port: %v", got.Addr, err)
	}
}

func splitHostPort(hostport string) (string, string, error) {
	i := strings.LastIndex(hostport, ":")
	if i < 0 {
		return "", "", errors.New("no port")
	}
	return hostport[:i], hostport[i+1:], nil
}

// TestATCPListenerRefusesAnythingButLoopback is the boundary: a wider bind is
// refused by the listener, not trusted to the caller, and so is a wider dial.
func TestATCPListenerRefusesAnythingButLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", "192.168.1.5:0", "example.com:0", ":0"} {
		if _, err := Listen(Address{Channel: "test", Kind: kindTCP, Addr: addr}, ""); err == nil {
			t.Fatalf("%q was accepted", addr)
		}
	}
	for _, addr := range []string{"10.0.0.1:5000", "example.com:5000", ":5000"} {
		if _, err := DialConn(context.Background(), Address{Channel: "test", Kind: kindTCP, Addr: addr}, ""); err == nil {
			t.Fatalf("dial %q was accepted", addr)
		}
	}
}

func TestLocalhostResolvesAsLoopback(t *testing.T) {
	l, err := Listen(Address{Channel: "test", Kind: kindTCP, Addr: "localhost:0"}, "")
	if err != nil {
		t.Fatalf("listen on localhost: %v", err)
	}
	defer func() { _ = l.Close() }()
	if !strings.HasPrefix(l.Address().Addr, "127.0.0.1:") {
		t.Fatalf("address = %+v", l.Address())
	}
}

// TestAHandshakeSurvivesATCPPipe is the whole point of the transport: a tcp
// connection carries the same handshake, token and frames a pipe does, and a
// wrong token is refused on it exactly as on a pipe.
func TestAHandshakeSurvivesATCPPipe(t *testing.T) {
	l, err := Listen(Address{Channel: "test", Name: "daemon", Kind: kindTCP, Addr: "127.0.0.1:0"}, "")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = l.Close() }()

	servedc := make(chan struct {
		conn *Conn
		err  error
	}, 1)
	go func() {
		nc, err := l.Accept()
		if err != nil {
			servedc <- struct {
				conn *Conn
				err  error
			}{nil, err}
			return
		}
		c, err := Serve(nc, Config{Token: "shared", Role: "daemon"})
		servedc <- struct {
			conn *Conn
			err  error
		}{c, err}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	conn, err := Dial(ctx, l.Address(), "", Config{Token: "shared", Role: "cli"})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	conn.Close()

	res := <-servedc
	if res.err != nil {
		t.Fatalf("Serve: %v", res.err)
	}
	res.conn.Close()

	// A stranger's token is refused on the same wire. The server it talks to is
	// started first: the dial must find an instance waiting, as any client does.
	go func() {
		nc, _ := l.Accept()
		if nc != nil {
			_, _ = Serve(nc, Config{Token: "shared", Role: "daemon"})
		}
	}()
	strangerCtx, cancelStranger := context.WithTimeout(context.Background(), testTimeout)
	defer cancelStranger()
	_, err = Dial(strangerCtx, l.Address(), "", Config{Token: "wrong", Role: "cli"})
	if err == nil || !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong token = %v, want ErrUnauthorized", err)
	}
}

// TestAddressStringNamesTheTransport keeps the log form honest: a tcp address
// does not render as a pipe path.
func TestAddressStringNamesTheTransport(t *testing.T) {
	a := Address{Channel: "stable", Kind: kindTCP, Addr: "127.0.0.1:5000"}
	if s := a.String(); !strings.HasPrefix(s, "tcp:") || !strings.Contains(s, "127.0.0.1:5000") {
		t.Fatalf("String() = %q", s)
	}
	native := Address{Channel: "stable", Name: "daemon"}
	if s := native.String(); strings.HasPrefix(s, "tcp:") {
		t.Fatalf("native String() = %q", s)
	}
}

// TestAJSONAddressRoundTripsItsKind guards the wire: an address that crosses a
// method payload carries its transport with it, and an older peer that reads
// the object simply leaves the unknown fields empty.
func TestAJSONAddressRoundTripsItsKind(t *testing.T) {
	payload, err := json.Marshal(Address{Channel: "stable", Kind: kindTCP, Addr: "127.0.0.1:5000"})
	if err != nil {
		t.Fatal(err)
	}
	var got Address
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != kindTCP || got.Addr != "127.0.0.1:5000" {
		t.Fatalf("round trip = %+v", got)
	}
}
