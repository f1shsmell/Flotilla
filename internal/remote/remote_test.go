package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/f1shsmell/flotilla/internal/ipc"
	"github.com/f1shsmell/flotilla/internal/session"
)

func TestMain(m *testing.M) {
	if isFakeSSH() {
		runFakeSSH(os.Args[1:])
		os.Exit(0)
	}
	os.Exit(m.Run())
}

var farSeq int

// farDaemon is a real ipc endpoint on loopback playing the far machine's
// daemon: same handshake, same token gate, daemon.status answered while it is
// healthy. The forwarder and the supervisor exercise it through exactly the
// path a client would — the pump dials its hostport as `-W` says.
type farDaemon struct {
	addr    string // hostport, what -W carries
	closeFn func()
	setAsk  func(bool)
}

func startFarDaemon(t *testing.T, token string) *farDaemon {
	t.Helper()

	l, err := ipc.Listen(ipc.Address{Channel: fmt.Sprintf("test-far-%d", farSeqN()), Name: "daemon", Kind: ipc.TCP, Addr: "127.0.0.1:0"}, "")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })

	healthy := make(chan bool, 1)
	healthy <- true
	setHealthy := func(ok bool) { healthy <- ok }
	current := true

	var servedMu sync.Mutex
	var served []*ipc.Conn
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			// A not-healthy far daemon accepts and answers nothing, which is
			// what a hung machine looks like through the forward.
			select {
			case current = <-healthy:
			default:
			}
			if !current {
				_ = conn.Close()
				continue
			}
			c, err := ipc.Serve(conn, ipc.Config{
				Token: token,
				Role:  "daemon",
				Handler: func(_ context.Context, _ *ipc.Conn, method string, _ json.RawMessage) (any, error) {
					if method != session.MethodDaemonStatus {
						return nil, ipc.ErrNoHandler
					}
					return map[string]any{"fleet": 1}, nil
				},
			})
			if err != nil {
				continue
			}
			// The handshake reply rides an async writer, so the served
			// connection is held, never closed early: a close that races the
			// writer drops the reply and the client reads a dead socket. The
			// client's own close is what ends each connection; cleanup takes
			// the rest.
			servedMu.Lock()
			served = append(served, c)
			servedMu.Unlock()
		}
	}()
	t.Cleanup(func() {
		servedMu.Lock()
		for _, c := range served {
			c.Close()
		}
		servedMu.Unlock()
	})

	return &farDaemon{
		addr:    l.Address().Addr,
		closeFn: func() { _ = l.Close() },
		setAsk:  setHealthy,
	}
}

func farSeqN() int {
	farSeq++
	return farSeq
}

func (f *farDaemon) stopServing() { f.setAsk(false) }

func startForwarder(t *testing.T, far *farDaemon, mode string) *Forwarder {
	t.Helper()

	t.Setenv(fakeSSHEnv, "1")
	t.Setenv(fakeSSHModeEnv, mode)

	l, err := ipc.Listen(ipc.Address{Channel: fmt.Sprintf("test-fwd-%d", farSeqN()), Name: "fwd", Kind: ipc.TCP, Addr: "127.0.0.1:0"}, "")
	if err != nil {
		t.Fatalf("bind the forward's local end: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })

	f := &Forwarder{
		l:      l,
		target: "user@far",
		remote: far.addr,
		ssh:    fakeSSHBinary(t),
	}
	go f.acceptLoop()
	return f
}

func fastSupervisor(token string, fwd *Forwarder) *Supervisor {
	return NewSupervisor(SupervisorConfig{
		Name:         "build-01",
		Forward:      fwd,
		Token:        token,
		Client:       "test",
		Keepalive:    150 * time.Millisecond,
		Probe:        2 * time.Second,
		BackoffStart: 100 * time.Millisecond,
		BackoffCap:   400 * time.Millisecond,
	})
}

func waitForState(t *testing.T, s *Supervisor, want State, within time.Duration) {
	t.Helper()

	deadline := time.After(within)
	for {
		if snap := s.Snapshot(); snap.State == want {
			return
		}
		select {
		case <-s.Changed():
		case <-deadline:
			snap := s.Snapshot()
			t.Fatalf("the supervisor stayed %s, want %s (last error: %q)",
				snap.State, want, snap.LastError)
		}
	}
}

const fastWithin = 10 * time.Second

func TestAForwardCarriesAHandshakeAndATokenGate(t *testing.T) {
	const token = "shared"
	far := startFarDaemon(t, token)
	fwd := startForwarder(t, far, "")

	ctx, cancel := context.WithTimeout(context.Background(), fastWithin)
	defer cancel()
	conn, err := ipc.Dial(ctx, fwd.Address(), "", ipc.Config{Token: token, Role: "cli", Client: "test"})
	if err != nil {
		t.Fatalf("dial through the forward: %v", err)
	}
	conn.Close()
}

func TestAWrongTokenIsRefusedThroughTheForward(t *testing.T) {
	const token = "shared"
	far := startFarDaemon(t, token)
	fwd := startForwarder(t, far, "")

	ctx, cancel := context.WithTimeout(context.Background(), fastWithin)
	defer cancel()
	_, err := ipc.Dial(ctx, fwd.Address(), "", ipc.Config{Token: "wrong", Role: "cli"})
	if err == nil || !errors.Is(err, ipc.ErrUnauthorized) {
		t.Fatalf("wrong token through the forward = %v, want ErrUnauthorized", err)
	}
}

func TestAPumpDeathCostsOneConnectionNotTheListener(t *testing.T) {
	const token = "shared"
	far := startFarDaemon(t, token)
	fwd := startForwarder(t, far, "exit")

	// The pump dies under the first client: the handshake finds no reader, and
	// the client learns it as a dropped connection, fast.
	ctx, cancel := context.WithTimeout(context.Background(), fastWithin)
	_, err := ipc.Dial(ctx, fwd.Address(), "", ipc.Config{Token: token, Role: "cli"})
	cancel()
	if err == nil {
		t.Fatal("a dying pump must not answer a handshake")
	}

	// The listener survives, and the next connection rides a fresh pump. The
	// mode variable goes back to a working pump; unsetting it entirely would
	// let the next spawn run the test suite instead of the helper.
	_ = os.Setenv(fakeSSHModeEnv, "")
	ctx2, cancel2 := context.WithTimeout(context.Background(), fastWithin)
	defer cancel2()
	conn, err := ipc.Dial(ctx2, fwd.Address(), "", ipc.Config{Token: token, Role: "cli"})
	if err != nil {
		t.Fatalf("dial after the pump died: %v", err)
	}
	conn.Close()
}

func TestASupervisorWalksConnectingToLiveAndBackToReconnecting(t *testing.T) {
	const token = "shared"
	far := startFarDaemon(t, token)
	fwd := startForwarder(t, far, "")

	s := fastSupervisor(token, fwd)
	defer s.Close()
	waitForState(t, s, StateLive, fastWithin)

	// The far daemon stops answering: the next keepalive fails, and the state
	// says reconnecting rather than pretending to be live.
	far.stopServing()
	waitForState(t, s, StateReconnect, fastWithin)
}

func TestASupervisorRecoversWhenTheFarDaemonAnswersAgain(t *testing.T) {
	const token = "shared"
	far := startFarDaemon(t, token)
	fwd := startForwarder(t, far, "")

	s := fastSupervisor(token, fwd)
	defer s.Close()
	waitForState(t, s, StateLive, fastWithin)

	far.stopServing()
	waitForState(t, s, StateReconnect, fastWithin)

	far.setAsk(true)
	waitForState(t, s, StateLive, fastWithin)
}

func TestAClosedSupervisorReportsStopped(t *testing.T) {
	const token = "shared"
	far := startFarDaemon(t, token)
	fwd := startForwarder(t, far, "")

	s := fastSupervisor(token, fwd)
	waitForState(t, s, StateLive, fastWithin)
	s.Close()

	snap := s.Snapshot()
	if snap.State != StateStopped {
		t.Fatalf("after Close: %s, want stopped", snap.State)
	}
	// Close is idempotent.
	s.Close()
}

func TestAFreshSupervisorIsConnecting(t *testing.T) {
	const token = "shared"
	far := startFarDaemon(t, token)
	fwd := startForwarder(t, far, "")

	s := fastSupervisor(token, fwd)
	defer s.Close()

	snap := s.Snapshot()
	if snap.State != StateConnecting && snap.State != StateLive {
		t.Fatalf("a fresh supervisor reports %s, want connecting or already live", snap.State)
	}
	waitForState(t, s, StateLive, fastWithin)
}

// portOf reads the port out of a 127.0.0.1:P hostport, which is the only
// spelling the pool's Remote.Port field carries.
func portOf(hostport string) int {
	i := len(hostport) - 1
	for i >= 0 && hostport[i] != ':' {
		i--
	}
	if i < 0 {
		return 0
	}
	port := 0
	for _, c := range hostport[i+1:] {
		if c < '0' || c > '9' {
			return 0
		}
		port = port*10 + int(c-'0')
	}
	return port
}
