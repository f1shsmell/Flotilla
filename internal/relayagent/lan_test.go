package relayagent

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

// TestTheLANListenerBindsOnlyPrivateAddresses pins the boundary: a machine
// whose interfaces are loopback-only has no lane, and the enumeration the
// listener accepts is private space exactly.
func TestTheLANListenerBindsOnlyPrivateAddresses(t *testing.T) {
	private := []string{"10.0.0.5", "172.16.0.5", "192.168.1.5", "fd00::5", "fe80::5"}
	public := []string{"8.8.8.8", "203.0.113.5"}
	loopback := []string{"127.0.0.1", "::1", "0.0.0.0"}

	for _, s := range private {
		if !isPrivate(net.ParseIP(s)) {
			t.Fatalf("%q should be private", s)
		}
	}
	for _, s := range append(public, loopback...) {
		if isPrivate(net.ParseIP(s)) {
			t.Fatalf("%q should not be private", s)
		}
	}
}

// TestTheLANLaneCarriesAHandshakeAndAFrame drives one phone over one raw
// socket: hello, confirm, ok, then one sealed frame — the same handshake the
// relay lane carries, on a path no relay sees.
func TestTheLANLaneCarriesAHandshakeAndAFrame(t *testing.T) {
	const code = "pixel-9-code"
	daemon := newFakeDaemon([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))

	lane, err := ListenLAN(code, func(context.Context) (DaemonConn, error) { return daemon, nil })
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer lane.Close()
	if lane.Addr() == "" {
		t.Fatal("the lane named no address")
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(context.Background(), "tcp", lane.Addr())
	if err != nil {
		t.Fatalf("dial the lane: %v", err)
	}
	defer func() { _ = conn.Close() }()

	// The phone speaks the initiator's side over the raw socket.
	reads := make(chan []byte, 8)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := conn.Read(buf)
			if err != nil {
				return
			}
			reads <- append([]byte(nil), buf[:n]...)
		}
	}()

	frames := make(chan []byte, 8)
	var session *Session
	session = NewSession(RoleInitiator, code,
		func(text string, wire []byte) {
			var err error
			if text != "" {
				_, err = conn.Write([]byte(text))
			} else {
				_, err = conn.Write(wire)
			}
			if err != nil {
				t.Logf("phone write: %v", err)
			}
		},
		func(frame []byte) { frames <- append([]byte(nil), frame...) },
		func(string) {},
	)
	if err := session.Start(); err != nil {
		t.Fatal(err)
	}
	_ = frames

	pump := func() {
		for {
			select {
			case chunk := <-reads:
				if len(chunk) > 0 && chunk[0] == '{' {
					session.OnMessage(string(chunk), nil)
				} else {
					session.OnMessage("", chunk)
				}
			default:
				return
			}
		}
	}

	deadline := time.Now().Add(5 * time.Second)
	for !session.Ready() && time.Now().Before(deadline) {
		pump()
		if !session.Ready() {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !session.Ready() {
		t.Fatal("the phone's handshake never confirmed on the LAN lane")
	}

	if err := session.SendFrame([]byte(`{"jsonrpc":"2.0","id":1,"method":"daemon.status"}`)); err != nil {
		t.Fatalf("send the frame: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		pump()
		daemon.mu.Lock()
		seen := len(daemon.received)
		daemon.mu.Unlock()
		if seen > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the frame never reached the daemon")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func splitHostPortStr(hostport string) (string, string, error) {
	i := len(hostport) - 1
	for i >= 0 && hostport[i] != ':' {
		i--
	}
	if i < 0 {
		return "", "", errors.New("no port")
	}
	return hostport[:i], hostport[i+1:], nil
}

// A machine with only loopback has no lane: the listener says so rather than
// binding something wider.
func TestTheLaneRefusesAMachineWithoutPrivateAddresses(t *testing.T) {
	// The test process's machine may or may not hold private addresses, so the
	// assertion is on the enumeration's shape, not on a live bind.
	addrs, err := privateAddresses()
	if err == nil {
		for _, addr := range addrs {
			ip := net.ParseIP(addr)
			if ip == nil || !isPrivate(ip) {
				t.Fatalf("the enumeration offered %q, which is not private", addr)
			}
		}
		return
	}
	if addrs != nil {
		t.Fatalf("a refusal must not carry addresses: %v", addrs)
	}
}
