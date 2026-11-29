package relayagent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// The relay client is the desktop side of the far lane's transport: one
// outbound connection per paired device, registered by that device's routing
// token hash, carrying tunnel frames the relay wraps and unwraps but never
// reads. Inside a tunnel the agent is the E2E responder, and the plaintext
// the handshake unlocks is the daemon's own wire — so a phone that completes
// the handshake is, from the daemon's point of view, another client on
// another connection.

const (
	// heartbeatEvery is how often the connection is proven: a half-open
	// socket reports no error to the writer, and the only honest answer is a
	// ping that must come back.
	heartbeatEvery = 15 * time.Second
	// backoffStart and backoffCap shape the reconnect schedule; any successful
	// registration resets it.
	backoffStart = 1 * time.Second
	backoffCap   = 30 * time.Second
)

// debugLane is a test's window into the relay lane's frames.
var debugLane func(string)

// replacedErr reports the relay's preemption: a second agent registered the
// same device's room, and the old connection was closed with 4000. It is not
// reconnected automatically — the user pairs again or reconnects by hand.
var errReplaced = errors.New("relayagent: this agent was replaced by another")

// Dialer opens one websocket to the relay. The real one dials wss; a test
// dials its own server.
type Dialer func(ctx context.Context, tokenHash string) (*websocket.Conn, error)

// DaemonConnector opens one authenticated connection to the local daemon on
// a phone's behalf. Each tunnel gets its own connection, which is what keeps
// one phone's seen state apart from another's.
type DaemonConnector func(ctx context.Context) (DaemonConn, error)

// DaemonConn is the slice of the daemon connection a tunnel needs: framed
// control in, framed control out, closed when the tunnel ends.
type DaemonConn interface {
	SendControl(payload []byte) error
	RecvControl() ([]byte, error)
	Close()
}

// Agent runs the far lane for one or more paired devices.
type Agent struct {
	relay   Dialer
	dial    DaemonConnector
	devices []DeviceCredential
	logger  *slog.Logger
	// onDevice fires when a tunnel's handshake confirms, naming the device
	// whose code proved itself. The agent's owner records the last-seen fact
	// from it; the callback must not block.
	onDevice func(name string)
}

// DeviceCredential is one paired device as the agent serves it.
type DeviceCredential struct {
	Name string
	Code string
}

// NewAgent builds one agent over its dependencies. The real binary wires the
// websocket dialer and the daemon connector; tests wire their own.
func NewAgent(devices []DeviceCredential, relay Dialer, dial DaemonConnector, logger *slog.Logger) *Agent {
	if logger == nil {
		logger = slog.Default()
	}
	return &Agent{devices: devices, relay: relay, dial: dial, logger: logger}
}

// OnDevice installs the confirmed-device callback.
func (a *Agent) OnDevice(fn func(name string)) { a.onDevice = fn }

// Run serves every device until the context ends. Each device's lane runs
// independently: one relay being down never silences another device's link.
func (a *Agent) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, device := range a.devices {
		wg.Add(1)
		go func(device DeviceCredential) {
			defer wg.Done()
			a.serveDevice(ctx, device)
		}(device)
	}
	wg.Wait()
}

// serveDevice is one device's reconnect loop: dial, register, serve tunnels,
// repeat. Preemption is the exit that does not loop — the room has a newer
// agent in it.
func (a *Agent) serveDevice(ctx context.Context, device DeviceCredential) {
	backoff := backoffStart
	for {
		if ctx.Err() != nil {
			return
		}
		err := a.serveOnce(ctx, device)
		if err == nil || errors.Is(err, context.Canceled) {
			return
		}
		// A lane that served at all — any tunnel opened — proved the relay and
		// the network alive, which is what resets the backoff.
		if errors.Is(err, errReplaced) {
			a.logger.Info("this agent was replaced", "device", device.Name)
			return
		}
		a.logger.Warn("the relay lane dropped", "device", device.Name, "err", err.Error())

		delay := backoff
		if backoff < backoffCap {
			backoff *= 2
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (a *Agent) serveOnce(ctx context.Context, device DeviceCredential) error {
	routingToken := RoutingToken(device.Code)
	conn, err := a.relay(ctx, TokenHash(routingToken))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	if err := register(conn, TokenHash(routingToken), device.Name); err != nil {
		return err
	}

	tunnels := newTunnelSet(a.dial, device.Code, device.Name, a.logger, a.onDevice)
	defer tunnels.closeAll()

	// The heartbeat is a writer only; the read loop below owns every read on
	// this connection, register's reply included.
	go func() {
		ticker := time.NewTicker(heartbeatEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				_ = conn.Close()
				return
			case <-ticker.C:
				_ = conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
			}
		}
	}()

	for {
		_, payload, err := conn.ReadMessage()
		if err != nil {
			return fmt.Errorf("read from the relay: %w", err)
		}
		if err := tunnels.deliver(conn, payload); err != nil {
			return err
		}
	}
}

// register says who this connection serves and waits for the relay's answer.
func register(conn *websocket.Conn, tokenHash, name string) error {
	payload, _ := json.Marshal(map[string]string{
		"t":         "register",
		"tokenHash": tokenHash,
		"name":      name,
	})
	if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
		return fmt.Errorf("register: %w", err)
	}
	_, reply, err := conn.ReadMessage()
	if err != nil {
		return fmt.Errorf("read the register answer: %w", err)
	}
	var ack struct {
		T       string `json:"t"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(reply, &ack); err != nil {
		return fmt.Errorf("decode the register answer: %w", err)
	}
	switch ack.T {
	case "registered":
		return nil
	case "error":
		return fmt.Errorf("the relay refused the registration: %s", ack.Message)
	default:
		return fmt.Errorf("the relay answered %q", ack.T)
	}
}

// tunnelSet holds the tunnels one relay connection carries. One connection
// serves one device, so every tunnel here shares that device's code.
type tunnelSet struct {
	dial       DaemonConnector
	code       string
	deviceName string
	logger     *slog.Logger
	onDevice   func(string)
	mu         sync.Mutex
	open       map[string]*tunnel
}

func newTunnelSet(dial DaemonConnector, code, deviceName string, logger *slog.Logger, onDevice func(string)) *tunnelSet {
	return &tunnelSet{dial: dial, code: code, deviceName: deviceName, logger: logger, onDevice: onDevice, open: make(map[string]*tunnel)}
}

// deliver routes one relay message. A wopen starts a tunnel; a wmsg feeds
// the tunnel's E2E session or its daemon connection; a wclose ends it.
func (t *tunnelSet) deliver(conn *websocket.Conn, payload []byte) error {
	var frame struct {
		T    string `json:"t"`
		ID   string `json:"id"`
		Path string `json:"path"`
		S    string `json:"s"`
		B    string `json:"b"`
		Code int    `json:"code"`
	}
	// An unparseable frame is not a broken lane: the relay also carries
	// frames this build never asked for, like a push notification. The parse
	// error is deliberately dropped — deliver routes by what it can read.
	_ = json.Unmarshal(payload, &frame)
	if os.Getenv("FLT_RELAY_TRACE") != "" {
		fmt.Fprintf(os.Stderr, "RELAY: deliver %s id=%s\n", frame.T, frame.ID)
	}
	switch frame.T {
	case "wopen":
		tunnel, err := newTunnel(t.dial, t.code, t.deviceName, t.logger, frame.ID, conn, t.onDevice)
		if err != nil {
			t.drop(frame.ID)
			sendTunnelErr(conn, frame.ID, err.Error())
			return nil
		}
		// Registered before the relay is told: a phone that answers the
		// wopened instantly must find the tunnel here, or its hello dies.
		t.mu.Lock()
		t.open[frame.ID] = tunnel
		t.mu.Unlock()
		go tunnel.pump()
		opened, _ := json.Marshal(map[string]string{"t": "wopened", "id": frame.ID})
		_ = conn.WriteMessage(websocket.TextMessage, opened)
		return nil
	case "wmsg":
		t.mu.Lock()
		tunnel := t.open[frame.ID]
		t.mu.Unlock()
		if tunnel == nil {
			return nil
		}
		if debugLane != nil {
			debugLane(fmt.Sprintf("tunnel wmsg: s=%d b=%d", len(frame.S), len(frame.B)))
		}
		if frame.S != "" {
			tunnel.session.OnMessage(frame.S, nil)
			return nil
		}
		// A base64 body the relay corrupted drops the frame, not the lane:
		// the phone's session outlives one unreadable frame.
		wire, err := base64.StdEncoding.DecodeString(frame.B)
		if err == nil {
			tunnel.session.OnMessage("", wire)
		}
		return nil
	case "wclose":
		t.drop(frame.ID)
		return nil
	default:
		return nil
	}
}

func (t *tunnelSet) drop(id string) {
	t.mu.Lock()
	tunnel := t.open[id]
	delete(t.open, id)
	t.mu.Unlock()
	if tunnel != nil {
		tunnel.close()
	}
}

func (t *tunnelSet) closeAll() {
	t.mu.Lock()
	tunnels := t.open
	t.open = make(map[string]*tunnel)
	t.mu.Unlock()
	for _, tunnel := range tunnels {
		tunnel.close()
	}
}

// tunnel is one phone's E2E session and the daemon connection its plaintext
// rides through. The E2E session's plaintext is the daemon's own wire, so
// the bridge is two pumps and nothing else.
type tunnel struct {
	id         string
	conn       *websocket.Conn
	session    *Session
	daemon     DaemonConn
	logger     *slog.Logger
	deviceCode string
	deviceName string
	onDevice   func(string)
	ready      chan struct{}
	mu         sync.Mutex
	closed     bool
}

// handshakeWait bounds the pump's wait for a confirmed handshake. A tunnel
// that cannot confirm in a minute is not carrying anything worth keeping.
const handshakeWait = time.Minute

func newTunnel(dial DaemonConnector, code, deviceName string, logger *slog.Logger, id string, conn *websocket.Conn, onDevice func(string)) (*tunnel, error) {
	daemon, err := dial(context.Background())
	if err != nil {
		return nil, fmt.Errorf("open the daemon connection: %w", err)
	}
	t := &tunnel{
		id:         id,
		conn:       conn,
		daemon:     daemon,
		logger:     logger,
		deviceCode: code,
		deviceName: deviceName,
		onDevice:   onDevice,
		ready:      make(chan struct{}),
	}
	// The agent answers phones, so the tunnel's E2E session is the responder.
	t.session = NewSession(RoleResponder, code,
		func(text string, wire []byte) { t.send(text, wire) },
		func(frame []byte) {
			// Plaintext is the daemon's wire: one frame in, one control
			// message out, in order.
			if err := daemon.SendControl(frame); err != nil {
				t.close()
			}
		},
		func(message string) {
			logger.Info("a tunnel's handshake failed", "tunnel", id, "err", message)
			t.close()
		},
	)
	// The pump waits on this side's ready, which the handshake closes. The
	// setter lands before any message can arrive: deliver is synchronous.
	t.session.OnReady(func() { close(t.ready) })
	return t, nil
}

func (t *tunnel) send(text string, wire []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	if text != "" {
		payload, _ := json.Marshal(map[string]string{"t": "wmsg", "id": t.id, "s": text})
		_ = t.conn.WriteMessage(websocket.TextMessage, payload)
		return
	}
	payload, _ := json.Marshal(map[string]string{"t": "wmsg", "id": t.id, "b": base64.StdEncoding.EncodeToString(wire)})
	_ = t.conn.WriteMessage(websocket.TextMessage, payload)
}

// pump reads the daemon connection until it ends, sealing everything into
// the tunnel — but only once the handshake confirmed: before that, the
// daemon's frames have no keys to travel under, and a queued one would fail
// the session it was meant for.
func (t *tunnel) pump() {
	select {
	case <-t.ready:
	case <-time.After(handshakeWait):
		t.close()
		return
	}
	for {
		payload, err := t.daemon.RecvControl()
		if err != nil {
			t.close()
			return
		}
		if err := t.session.SendFrame(payload); err != nil {
			t.close()
			return
		}
	}
}

func (t *tunnel) close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	t.mu.Unlock()
	t.daemon.Close()
	payload, _ := json.Marshal(map[string]any{"t": "wclose", "id": t.id, "code": 1000})
	_ = t.conn.WriteMessage(websocket.TextMessage, payload)
}

func sendTunnelErr(conn *websocket.Conn, id, message string) {
	payload, _ := json.Marshal(map[string]string{"t": "werr", "id": id, "message": message})
	_ = conn.WriteMessage(websocket.TextMessage, payload)
}
