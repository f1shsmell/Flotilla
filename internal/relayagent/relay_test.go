package relayagent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// The integration test wires the whole lane in one process: an in-process
// relay double (same wire behaviour as the reference fixture — rooms keyed by
// token hash, tunnels wrapped as wmsg), the agent on one end, the test
// playing the phone on the other. What must survive the trip is a
// daemon.status request: sealed on the phone, routed by the relay, bridged by
// the agent to a daemon connection, answered, sealed again, delivered.

// fakeRelay is the relay's wire behaviour in one struct.
type fakeRelay struct {
	notes       []string
	mu          sync.Mutex
	agents      map[string]*websocket.Conn
	phones      map[string]*websocket.Conn
	pending     map[string][][]byte
	tunnelsOpen map[string]bool
	dialCount   int
	server      *httptest.Server
	upgrader    websocket.Upgrader
}

func newFakeRelay() *fakeRelay {
	r := &fakeRelay{
		agents:      make(map[string]*websocket.Conn),
		phones:      make(map[string]*websocket.Conn),
		pending:     make(map[string][][]byte),
		tunnelsOpen: make(map[string]bool),
	}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := r.upgrader.Upgrade(w, req, nil)
		if err != nil {
			return
		}
		tokenHash := req.URL.Query().Get("th")
		if tokenHash == "" {
			// The phone path spells the routing token in the URL; the relay
			// hashes it to find the room, exactly as the real one does.
			parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
			if len(parts) >= 2 && parts[0] == "c" {
				tokenHash = TokenHash(parts[1])
			}
		}
		switch {
		case req.URL.Path == "/agent":
			r.mu.Lock()
			r.agents[tokenHash] = conn
			r.dialCount++
			r.mu.Unlock()
			r.note("agent registered with th=" + tokenHash)
			_ = conn.WriteMessage(websocket.TextMessage, mustJSON(map[string]string{"t": "registered"}))
			r.pumpAgent(tokenHash, conn)
		default:
			// The phone path. A phone that arrives after the agent opens the
			// tunnel immediately; a phone that arrives first is not served —
			// the real relay queues it, and this test always dials after.
			r.mu.Lock()
			agent := r.agents[tokenHash]
			r.phones[tokenHash] = conn
			r.mu.Unlock()
			r.note("phone dialed th=" + tokenHash + " agent-found=" + fmt.Sprint(agent != nil))
			if agent == nil {
				_ = conn.Close()
				return
			}
			werr := agent.WriteMessage(websocket.TextMessage, mustJSON(map[string]string{"t": "wopen", "id": "t1"}))
			r.note("wopen sent: " + fmt.Sprint(werr == nil))
			r.mu.Lock()
			r.tunnelsOpen[tokenHash] = true
			r.mu.Unlock()
			r.pumpPhone(tokenHash, conn, agent)
		}
	}))
	return r
}

func (r *fakeRelay) pumpAgent(tokenHash string, conn *websocket.Conn) {
	go func() {
		for {
			_, payload, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var frame struct {
				T  string `json:"t"`
				ID string `json:"id"`
			}
			if json.Unmarshal(payload, &frame) != nil {
				continue
			}
			// The agent's wmsg is relayed to the phone verbatim, and a
			// wopened is what releases the phone's early frames: the tunnel
			// exists from this message on.
			r.mu.Lock()
			phone := r.phones[tokenHash]
			pending := r.pending[tokenHash]
			r.pending[tokenHash] = nil
			r.mu.Unlock()
			if phone != nil {
				_ = phone.WriteMessage(websocket.TextMessage, payload)
			}
			if frame.T == "wopened" && phone != nil {
				for _, early := range pending {
					_ = phone.WriteMessage(websocket.TextMessage, early)
				}
			}
		}
	}()
}

// pumpPhone relays phone→agent. The agent's outbound wmsg is written by the
// tunnel itself, so this pump only needs the phone's half.
func (r *fakeRelay) pumpPhone(tokenHash string, phone, agent *websocket.Conn) {
	go func() {
		for {
			messageType, payload, err := phone.ReadMessage()
			if err != nil {
				return
			}
			// The tunnel may not exist on the agent yet: early frames buffer
			// until wopened, which is the fixture's own behaviour.
			//
			// Re-spell the phone's message as the relay spells it to the
			// agent: a tunnel id in front of the same bytes, a text frame in
			// s and a binary one in b — by message type, because the tunnel
			// payload's own JSON is none of the relay's business.
			var wrapped string
			if messageType == websocket.TextMessage {
				wrapped = string(mustJSON(map[string]string{"t": "wmsg", "id": "t1", "s": string(payload)}))
			} else {
				wrapped = string(mustJSON(map[string]string{"t": "wmsg", "id": "t1", "b": base64.StdEncoding.EncodeToString(payload)}))
			}

			r.mu.Lock()
			_, tunnelOpen := r.tunnelsOpen[tokenHash]
			r.mu.Unlock()
			if !tunnelOpen {
				r.mu.Lock()
				r.pending[tokenHash] = append(r.pending[tokenHash], []byte(wrapped))
				r.mu.Unlock()
				continue
			}
			_ = agent.WriteMessage(websocket.TextMessage, []byte(wrapped))
		}
	}()
}

// note records what the relay did, for a test that wants to see the wire.
func (r *fakeRelay) note(message string) {
	r.mu.Lock()
	r.notes = append(r.notes, message)
	r.mu.Unlock()
}

func (r *fakeRelay) dialAgent(ctx context.Context, tokenHash string) (*websocket.Conn, error) {
	u := strings.Replace(r.server.URL, "http://", "ws://", 1) + "/agent?th=" + tokenHash
	dialer := websocket.Dialer{}
	conn, resp, err := dialer.DialContext(ctx, u, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	return conn, err
}

// fakeDaemon answers each control request with one loaded reply, in order.
type fakeDaemon struct {
	mu       sync.Mutex
	received [][]byte
	replies  chan []byte
}

func newFakeDaemon(reply []byte) *fakeDaemon {
	d := &fakeDaemon{replies: make(chan []byte, 8)}
	d.replies <- reply
	return d
}

func (d *fakeDaemon) SendControl(payload []byte) error {
	d.mu.Lock()
	d.received = append(d.received, append([]byte(nil), payload...))
	d.mu.Unlock()
	return nil
}

func (d *fakeDaemon) RecvControl() ([]byte, error) {
	return <-d.replies, nil
}

func (d *fakeDaemon) Close() {}

func TestTheLaneCarriesADaemonStatusFromPhoneToDaemonAndBack(t *testing.T) {
	const code = "pixel-9-code"
	request := []byte(`{"jsonrpc":"2.0","id":1,"method":"daemon.status"}`)
	reply := []byte(`{"jsonrpc":"2.0","id":1,"result":{"sessions":[]}}`)
	daemon := newFakeDaemon(reply)

	relay := newFakeRelay()
	defer relay.server.Close()

	answers := make(chan []byte, 8)
	var session *Session

	agent := NewAgent([]DeviceCredential{{Name: "pixel 9", Code: code}},
		relay.dialAgent,
		func(ctx context.Context) (DaemonConn, error) { return daemon, nil },
		nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go agent.Run(ctx)

	// The agent registers; the phone dials after, which is the order the real
	// relay expects for an immediate tunnel.
	deadline := time.Now().Add(5 * time.Second)
	for {
		relay.mu.Lock()
		registered := relay.dialCount
		relay.mu.Unlock()
		if registered > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent never registered with the relay")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// The phone dials with its routing token, never the hash: the relay
	// hashes it to find the room, which is how it routes without the code.
	u := strings.Replace(relay.server.URL, "http://", "ws://", 1) + "/c/" + RoutingToken(code) + "/__alma_e2e__"
	dialer := websocket.Dialer{}
	phone, resp, err := dialer.Dial(u, nil)
	if err != nil {
		t.Fatalf("the phone could not dial the relay: %v", err)
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	defer phone.Close()

	session = NewSession(RoleInitiator, code,
		func(text string, wire []byte) {
			if text != "" {
				_ = phone.WriteMessage(websocket.TextMessage, []byte(text))
				return
			}
			_ = phone.WriteMessage(websocket.BinaryMessage, wire)
		},
		func(frame []byte) { answers <- append([]byte(nil), frame...) },
		func(message string) { t.Logf("phone session: %s", message) },
	)
	if err := session.Start(); err != nil {
		t.Fatal(err)
	}

	// One pump for the phone's reads, from the tunnel's wopened to the final
	// sealed answer.
	phoneReads := make(chan []byte, 16)
	go func() {
		for {
			_, payload, err := phone.ReadMessage()
			if err != nil {
				return
			}
			phoneReads <- payload
		}
	}()
	pump := func() {
		for {
			select {
			case payload := <-phoneReads:
				var frame struct {
					T string `json:"t"`
					S string `json:"s"`
					B string `json:"b"`
				}
				if json.Unmarshal(payload, &frame) != nil {
					continue
				}
				switch {
				case frame.T == "wopened":
					continue
				case frame.T == "wmsg" && frame.S != "":
					session.OnMessage(frame.S, nil)
				case frame.T == "wmsg" && frame.B != "":
					wire, err := base64.StdEncoding.DecodeString(frame.B)
					if err == nil {
						session.OnMessage("", wire)
					}
				}
			default:
				return
			}
		}
	}

	// Drive the handshake and the request with a pump between every step,
	// because the transport here is synchronous on demand.
	for i := 0; i < 50 && !session.Ready(); i++ {
		pump()
		if !session.Ready() {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !session.Ready() {
		relay.mu.Lock()
		notes := append([]string(nil), relay.notes...)
		relay.mu.Unlock()
		t.Fatalf("the phone's handshake never confirmed; relay notes: %v", notes)
	}

	if err := session.SendFrame(request); err != nil {
		t.Fatalf("send the request: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		pump()
		relay.mu.Lock()
		received := len(daemon.received)
		relay.mu.Unlock()
		if received > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the request never reached the daemon")
		}
		time.Sleep(20 * time.Millisecond)
	}
	daemon.mu.Lock()
	got := daemon.received[0]
	daemon.mu.Unlock()
	if string(got) != string(request) {
		t.Fatalf("the daemon read %q", got)
	}

	deadline = time.Now().Add(5 * time.Second)
	var answer []byte
	for {
		pump()
		select {
		case answer = <-answers:
		default:
		}
		if answer != nil {
			break
		}
		if time.Now().After(deadline) {
			daemon.mu.Lock()
			replies := len(daemon.received)
			daemon.mu.Unlock()
			t.Fatalf("the reply never reached the phone; daemon requests seen: %d", replies)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if string(answer) != string(reply) {
		t.Fatalf("the phone read %q", answer)
	}
}

func mustJSON(v any) []byte { payload, _ := json.Marshal(v); return payload }
