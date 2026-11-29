package relayagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/f1shsmell/flotilla/internal/ipc"
)

// DaemonBridge is the real DaemonConn: one authenticated connection to the
// local daemon, speaking the role the tunnel's device is allowed to speak.
// The tunnel's plaintext is JSON-RPC, so the bridge's job is correlation: the
// phone's request ids travel intact, the daemon's replies go back under the
// id they answer, and notifications flow as they arrive.
type DaemonBridge struct {
	conn *ipc.Conn

	mu      sync.Mutex
	pending map[string]chan json.RawMessage
	streams []chan []byte
	closed  bool
}

// NewDaemonBridge dials the local daemon. The role is the tunnel's, which is
// what puts the method gate between a paired device and this machine.
func NewDaemonBridge(ctx context.Context, addr ipc.Address, dir string, token, role, clientName string) (*DaemonBridge, error) {
	b := &DaemonBridge{pending: make(map[string]chan json.RawMessage)}
	conn, err := ipc.Dial(ctx, addr, dir, ipc.Config{
		Token:  token,
		Role:   role,
		Client: clientName,
		Handler: func(_ context.Context, _ *ipc.Conn, method string, params json.RawMessage) (any, error) {
			// A notification the daemon pushed — a streamed update, a
			// lifecycle change — is the tunnel's phone reading its own
			// session. It travels with its method and params intact.
			payload, marshalErr := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"method":  method,
				"params":  params,
			})
			if marshalErr == nil {
				b.deliver(payload)
			}
			return nil, nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("dial the local daemon: %w", err)
	}
	b.conn = conn
	return b, nil
}

// request is one JSON-RPC request the phone sent.
type request struct {
	ID           json.RawMessage `json:"id"`
	Method       string          `json:"method"`
	Params       json.RawMessage `json:"params"`
	Notification bool            `json:"-"`
}

// reply is one JSON-RPC reply the daemon sent.
type replyMsg struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
}

// SendControl carries one phone frame into the daemon: a request is called
// with its own id preserved, a notification is notified.
func (b *DaemonBridge) SendControl(payload []byte) error {
	var req request
	if err := json.Unmarshal(payload, &req); err != nil {
		return fmt.Errorf("decode the tunnel frame: %w", err)
	}
	if req.Method == "" {
		return errors.New("a tunnel frame named no method")
	}
	if req.ID == nil {
		return b.conn.Notify(req.Method, req.Params)
	}

	result, err := b.conn.Call(context.Background(), req.Method, req.Params)
	if err != nil {
		// The error travels as the protocol's error member, so the phone
		// reads the same shape a local client would.
		payload, marshalErr := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"error":   map[string]any{"code": -32000, "message": err.Error()},
		})
		if marshalErr == nil {
			b.deliver(payload)
			return nil
		}
		return err
	}
	payload, marshalErr := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      req.ID,
		"result":  json.RawMessage(result),
	})
	if marshalErr != nil {
		return fmt.Errorf("encode the reply: %w", marshalErr)
	}
	b.deliver(payload)
	return nil
}

// RecvControl blocks for the next frame the daemon produced on its own: a
// notification, or a streamed update the phone is attached to.
func (b *DaemonBridge) RecvControl() ([]byte, error) {
	ch := b.subscribe()
	select {
	case payload := <-ch:
		return payload, nil
	case <-context.Background().Done():
		return nil, errors.New("the bridge is closed")
	}
}

// deliver fans one outbound frame to every reader. A tunnel has one, so this
// is a hand-off, not a broadcast; the slice exists so Close can wake it.
func (b *DaemonBridge) deliver(payload []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, ch := range b.streams {
		select {
		case ch <- append([]byte(nil), payload...):
		default:
		}
	}
}

func (b *DaemonBridge) subscribe() chan []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	ch := make(chan []byte, 16)
	b.streams = append(b.streams, ch)
	return ch
}

// Close ends the connection and wakes every reader.
func (b *DaemonBridge) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	readers := b.streams
	b.streams = nil
	b.mu.Unlock()
	for _, ch := range readers {
		close(ch)
	}
	b.conn.Close()
}
