package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Handler serves one inbound method call. Returning an error sends the peer a
// failure reply; a notification has no reply channel, so its error is dropped.
// peer is the connection the call arrived on, which is how a server binds state
// to one client. Calls run concurrently; notifications run in arrival order on
// one goroutine, so a notification handler that blocks stalls the stream.
type Handler func(ctx context.Context, peer *Conn, method string, params json.RawMessage) (any, error)

// DataSink receives terminal bytes for one stream, and the connection they
// arrived on.
type DataSink func(peer *Conn, stream uint32, payload []byte)

// Config is what either side needs to start a connection.
type Config struct {
	// Token is the shared secret, read from the token file by the caller.
	Token string
	// Role names this side for the peer's logs: "daemon", "host", "cli", "gui".
	Role string
	// Client names the window or tool behind the connection, when it has one.
	// It is stable across the connections one client opens.
	Client string
	// Session names the session this connection is about, when it has one.
	Session string
	// Capabilities names what this side understands. Nil means Supported(),
	// which is what every real caller wants; a test sets it to act as an older
	// build that named none.
	Capabilities []Capability
	// Handler serves inbound calls; nil rejects them with ErrNoHandler, which
	// is what a data-only peer wants.
	Handler Handler
	// OnData receives inbound terminal bytes; nil drops them.
	OnData DataSink
	// HandshakeTimeout bounds the wait for the peer's handshake. Zero uses the
	// default: a peer that connects and then says nothing must not hold an
	// accept loop.
	HandshakeTimeout time.Duration
}

// handshakeTimeout is the default bound on the wait for a peer's handshake.
const handshakeTimeout = 10 * time.Second

func (c Config) handshakeTimeout() time.Duration {
	if c.HandshakeTimeout > 0 {
		return c.HandshakeTimeout
	}
	return handshakeTimeout
}

// handshakeDeadline is the earlier of the configured wait and the caller's own
// deadline: a caller on a short budget must not wait out the default.
func handshakeDeadline(ctx context.Context, timeout time.Duration) time.Time {
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		return d
	}
	return deadline
}

// Conn is one authenticated connection carrying both planes.
type Conn struct {
	rwc        net.Conn
	r          *Reader
	w          *Writer
	token      string
	role       string
	peer       string
	peerClient string
	peerCaps   []Capability
	client     string
	session    string
	caps       []Capability
	handler    Handler
	onData     DataSink

	nextID  atomic.Int64
	pendMu  sync.Mutex
	pending map[int64]chan rpcMessage

	notifyQ chan rpcMessage

	closed       chan struct{}
	shutdownOnce sync.Once
	cause        atomic.Pointer[error]
}

// Serve accepts an inbound connection: it reads the peer's handshake, verifies
// the token, answers with its own, then serves both planes.
func Serve(nc net.Conn, cfg Config) (*Conn, error) {
	c := newConn(nc, cfg)

	if err := nc.SetReadDeadline(time.Now().Add(cfg.handshakeTimeout())); err != nil {
		c.Close()
		return nil, fmt.Errorf("set the handshake deadline: %w", err)
	}

	hello, err := c.readHandshake()
	if err != nil {
		c.Close()
		return nil, err
	}
	if err := c.authorize(hello); err != nil {
		// Say why before closing: a silent drop is undiagnosable across a pipe.
		_ = c.sendHandshake(Handshake{
			Version:      ProtocolVersion,
			Capabilities: c.caps,
			Role:         c.role,
			Error:        err.Error(),
		})
		c.closeAfterFlush(flushTimeout)
		return nil, err
	}
	if err := c.sendHandshake(Handshake{
		Version:      ProtocolVersion,
		Capabilities: c.caps,
		Role:         c.role,
		Session:      c.session,
	}); err != nil {
		c.Close()
		return nil, err
	}
	if err := nc.SetReadDeadline(time.Time{}); err != nil {
		c.Close()
		return nil, fmt.Errorf("clear the handshake deadline: %w", err)
	}

	c.peer = hello.Role
	c.peerClient = hello.Client
	c.peerCaps = hello.Capabilities
	c.session = hello.Session
	go c.readNotifications()
	go c.readLoop()
	return c, nil
}

// Dial connects outward: it sends its handshake, reads the answer, and fails
// unless the peer accepted the token.
func Dial(ctx context.Context, addr Address, dir string, cfg Config) (*Conn, error) {
	nc, err := DialConn(ctx, addr, dir)
	if err != nil {
		return nil, err
	}

	c := newConn(nc, cfg)
	if err := nc.SetReadDeadline(handshakeDeadline(ctx, cfg.handshakeTimeout())); err != nil {
		_ = nc.Close()
		return nil, fmt.Errorf("set the handshake deadline: %w", err)
	}
	if err := c.sendHandshake(Handshake{
		Version:      ProtocolVersion,
		Capabilities: c.caps,
		Token:        cfg.Token,
		Role:         cfg.Role,
		Client:       cfg.Client,
		Session:      cfg.Session,
	}); err != nil {
		_ = nc.Close()
		return nil, err
	}

	hello, err := c.readHandshake()
	if err != nil {
		_ = nc.Close()
		return nil, err
	}
	if hello.Error != "" {
		_ = nc.Close()
		return nil, fmt.Errorf("%s rejected the connection: %s: %w", addr, hello.Error, ErrUnauthorized)
	}
	if err := versionCheck(hello.Version); err != nil {
		_ = nc.Close()
		return nil, err
	}
	if err := nc.SetReadDeadline(time.Time{}); err != nil {
		_ = nc.Close()
		return nil, fmt.Errorf("clear the handshake deadline: %w", err)
	}

	c.peer = hello.Role
	c.peerClient = hello.Client
	c.peerCaps = hello.Capabilities
	go c.readNotifications()
	go c.readLoop()
	return c, nil
}

func newConn(nc net.Conn, cfg Config) *Conn {
	caps := cfg.Capabilities
	if caps == nil {
		caps = Supported()
	}

	return &Conn{
		rwc:     nc,
		r:       NewReader(nc),
		w:       NewWriter(nc),
		token:   cfg.Token,
		role:    cfg.Role,
		client:  cfg.Client,
		session: cfg.Session,
		caps:    caps,
		handler: cfg.Handler,
		onData:  cfg.OnData,
		pending: make(map[int64]chan rpcMessage),
		notifyQ: make(chan rpcMessage, QueueDepth),
		closed:  make(chan struct{}),
	}
}

// Role reports this side's role.
func (c *Conn) Role() string { return c.role }

// Peer reports the role the peer announced, or "" before its handshake.
func (c *Conn) Peer() string { return c.peer }

// PeerCapabilities reports what the peer said it understands. A peer that named
// none reads as empty, which is what an older build looks like: it is served
// the fields that were always there and nothing more.
func (c *Conn) PeerCapabilities() []Capability { return c.peerCaps }

// Client reports the client this connection speaks for: the peer's name when
// this side dialled, or this side's own when the peer connected to it. It is
// empty for a client that named none.
func (c *Conn) Client() string {
	if c.peerClient != "" {
		return c.peerClient
	}
	return c.client
}

// Session reports the session this connection named, if any.
func (c *Conn) Session() string { return c.session }

// Done closes when the connection has stopped.
func (c *Conn) Done() <-chan struct{} { return c.closed }

// Err reports why the connection stopped, or ErrConnClosed after a clean Close.
func (c *Conn) Err() error {
	if p := c.cause.Load(); p != nil {
		return *p
	}
	return ErrConnClosed
}

// Alive reports whether the connection is still carrying traffic. A peer that
// went away is not an error to report, so this answers the question a status
// view actually asks.
func (c *Conn) Alive() bool {
	select {
	case <-c.closed:
		return false
	default:
		return true
	}
}

// Close stops the connection. Queued frames are dropped: a closed connection
// has nobody left to read them.
func (c *Conn) Close() { c.shutdown(nil) }

// flushTimeout bounds how long a final message may hold a closing connection
// open. A peer that stopped reading must not block the caller.
const flushTimeout = time.Second

// closeAfterFlush lets the frames already queued reach the peer before the
// transport goes away, which is what makes a rejection reason readable.
func (c *Conn) closeAfterFlush(timeout time.Duration) {
	c.w.Close()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-c.w.Done():
	case <-timer.C:
	}
	c.shutdown(nil)
}

func (c *Conn) shutdown(cause error) {
	c.shutdownOnce.Do(func() {
		if cause != nil {
			c.cause.Store(&cause)
		}
		c.w.Close()
		_ = c.rwc.Close()

		// Waiters watch closed, so their channels stay open: closing one here
		// would race a reply already on its way from handleControl.
		c.pendMu.Lock()
		c.pending = make(map[int64]chan rpcMessage)
		c.pendMu.Unlock()

		close(c.closed)
	})
}

// Call sends a request and waits for its response, or for ctx to expire.
func (c *Conn) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	resp, err := c.roundTrip(ctx, method, params)
	if err != nil {
		return nil, err
	}
	return resp.Result, nil
}

func (c *Conn) roundTrip(ctx context.Context, method string, params any) (rpcMessage, error) {
	id := c.nextID.Add(1)
	ch := make(chan rpcMessage, 1)

	c.pendMu.Lock()
	select {
	case <-c.closed:
		c.pendMu.Unlock()
		return rpcMessage{}, fmt.Errorf("call %q: %w", method, c.Err())
	default:
	}
	c.pending[id] = ch
	c.pendMu.Unlock()

	defer func() {
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
	}()

	payload, err := encodeRequest(id, method, params)
	if err != nil {
		return rpcMessage{}, err
	}
	if err := c.w.WriteControl(payload); err != nil {
		return rpcMessage{}, fmt.Errorf("call %q: %w", method, err)
	}

	select {
	case <-ctx.Done():
		return rpcMessage{}, fmt.Errorf("call %q: %w", method, errors.Join(ErrTimeout, ctx.Err()))
	case <-c.closed:
		return rpcMessage{}, fmt.Errorf("call %q: %w", method, c.Err())
	case resp := <-ch:
		if resp.Error != nil {
			return rpcMessage{}, &CallError{Method: method, Code: resp.Error.Code, Message: resp.Error.Message}
		}
		return resp, nil
	}
}

// Notify sends a request that expects no response.
func (c *Conn) Notify(method string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("encode params for %q: %w", method, err)
	}
	payload, err := json.Marshal(rpcMessage{Version: "2.0", Method: method, Params: raw})
	if err != nil {
		return fmt.Errorf("encode notification %q: %w", method, err)
	}
	return c.w.WriteControl(payload)
}

// SendData writes terminal bytes for one stream, blocking while the data queue
// is full so the PTY reader feels the backpressure.
func (c *Conn) SendData(stream uint32, payload []byte) error {
	return c.w.WriteData(stream, payload)
}

func (c *Conn) readLoop() {
	for {
		f, err := c.r.ReadFrame()
		if err != nil {
			if errors.Is(err, io.EOF) {
				c.shutdown(nil)
				return
			}
			c.shutdown(fmt.Errorf("read frame: %w", err))
			return
		}

		switch f.Kind {
		case KindData:
			if c.onData != nil {
				c.onData(c, f.Stream, f.Payload)
			}
		case KindControl:
			if !c.handleControl(f.Payload) {
				return
			}
		}
	}
}

// handleControl returns false when the connection must stop.
func (c *Conn) handleControl(payload []byte) bool {
	var msg rpcMessage
	if err := json.Unmarshal(payload, &msg); err != nil {
		// Not JSON means the peer is broken, not that one call failed: there is
		// no id to answer.
		c.shutdown(fmt.Errorf("decode control frame: %w", ErrProtocol))
		return false
	}

	switch {
	case msg.ID != nil && msg.Method == "":
		c.pendMu.Lock()
		ch, ok := c.pending[*msg.ID]
		c.pendMu.Unlock()
		if ok {
			ch <- msg
		}
		return true
	case msg.Method == "":
		c.shutdown(fmt.Errorf("control frame with neither id nor method: %w", ErrProtocol))
		return false
	case msg.ID == nil:
		select {
		case c.notifyQ <- msg:
			return true
		case <-c.closed:
			return false
		}
	default:
		go c.dispatch(msg)
		return true
	}
}

// readNotifications serves inbound notifications in arrival order from one
// goroutine: an update stream is meaning, and a goroutine per message reorders
// it. A queue rather than the read loop keeps a handler free to call back
// without waiting on the reply only the read loop can deliver.
func (c *Conn) readNotifications() {
	for {
		select {
		case <-c.closed:
			return
		case msg := <-c.notifyQ:
			c.dispatch(msg)
		}
	}
}

// replyKey carries the per-call reply gate a handler can register with. The
// value is a *replyGate, shared with the call it belongs to.
type replyKey struct{}

// replyGate collects the work a handler wants run once its reply is on the
// wire. Once the call has answered, the gate is closed: a callback registered
// afterwards would never run, so it runs at once instead of disappearing.
type replyGate struct {
	mu     sync.Mutex
	after  []func()
	closed bool
}

// register queues fn, or runs it now when the reply has already gone.
func (g *replyGate) register(fn func()) {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		// The reply is already out, so "after the reply" has no work left to
		// order against: running it here is what keeps a late handler correct
		// instead of silently losing its callback.
		fn()
		return
	}
	g.after = append(g.after, fn)
	g.mu.Unlock()
}

// close runs everything that was queued and refuses anything after it.
func (g *replyGate) close() {
	g.mu.Lock()
	after := g.after
	g.after = nil
	g.closed = true
	g.mu.Unlock()

	for _, fn := range after {
		fn()
	}
}

// OnReply runs fn once this call's reply is on the wire, or once it is known
// there will be none. A handler uses it to order work that must not overtake
// its own answer: a client that has not been told what it attached to must not
// receive live traffic for it first.
//
// Outside a served call there is no reply to wait for, so fn runs at once. The
// same is true of a call whose reply already went: the ordering it asked for is
// no longer possible, and dropping the work would be worse than running it late.
func OnReply(ctx context.Context, fn func()) {
	if gate, ok := ctx.Value(replyKey{}).(*replyGate); ok && gate != nil {
		gate.register(fn)
		return
	}
	fn()
}

// dispatch runs one inbound call and answers it.
func (c *Conn) dispatch(msg rpcMessage) {
	gate := &replyGate{}
	defer gate.close()

	ctx := context.WithValue(context.Background(), replyKey{}, gate)

	if c.handler == nil {
		if msg.ID != nil {
			_ = c.replyError(msg.ID, int(CodeUnknownMethod), ErrNoHandler.Error())
		}
		return
	}

	result, err := c.handler(ctx, c, msg.Method, msg.Params)
	if msg.ID == nil {
		return
	}
	if err != nil {
		// The class travels, not just the sentence: a caller branches on what
		// failed, and every layer above projects that class.
		_ = c.replyError(msg.ID, int(CodeOf(err)), err.Error())
		return
	}

	raw, err := json.Marshal(result)
	if err != nil {
		_ = c.replyError(msg.ID, int(CodeMethodFailed), fmt.Sprintf("encode result: %v", err))
		return
	}
	payload, err := json.Marshal(rpcMessage{Version: "2.0", ID: msg.ID, Result: raw})
	if err != nil {
		_ = c.replyError(msg.ID, int(CodeMethodFailed), fmt.Sprintf("encode response: %v", err))
		return
	}
	if len(payload) > MaxFrameSize {
		// The writer would refuse this frame and drop it, leaving the caller to
		// wait for a timeout it cannot tell from a slow peer.
		_ = c.replyError(msg.ID, int(CodeResponseTooLarge), ErrResponseTooLarge.Error())
		return
	}
	_ = c.w.WriteControl(payload)
}

func (c *Conn) replyError(id *int64, code int, message string) error {
	payload, err := json.Marshal(rpcMessage{
		Version: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: message},
	})
	if err != nil {
		return fmt.Errorf("encode error reply: %w", err)
	}
	return c.w.WriteControl(payload)
}

func (c *Conn) readHandshake() (Handshake, error) {
	f, err := c.r.ReadFrame()
	if err != nil {
		return Handshake{}, fmt.Errorf("read handshake: %w", err)
	}
	if f.Kind != KindControl {
		return Handshake{}, fmt.Errorf("first frame is not a handshake: %w", ErrProtocol)
	}
	return decodeHandshake(f.Payload)
}

func (c *Conn) sendHandshake(h Handshake) error {
	payload, err := encodeHandshake(h)
	if err != nil {
		return err
	}
	return c.w.WriteControl(payload)
}

// authorize rejects a handshake whose dialect is older than this build serves, or
// whose token does not match. The token check is constant-time and runs before
// any method is served. A newer dialect is not a rejection: its extra fields
// are simply not read here, and the capability set decides what is sent back.
func (c *Conn) authorize(hello Handshake) error {
	if err := versionCheck(hello.Version); err != nil {
		return err
	}
	if c.token == "" {
		return fmt.Errorf("no token configured: %w", ErrUnauthorized)
	}
	if !EqualToken(hello.Token, c.token) {
		return fmt.Errorf("token mismatch: %w", ErrUnauthorized)
	}
	return nil
}

// versionCheck refuses a peer that speaks an older dialect than this build can
// serve. The number is a floor rather than an equality: a peer above it speaks
// a newer dialect, and refusing it would make every later field addition break
// every earlier window — which is what the capability set exists to avoid.
func versionCheck(version int) error {
	if version < MinProtocolVersion {
		return fmt.Errorf("peer speaks protocol %d, this build serves %d and later: %w",
			version, MinProtocolVersion, ErrProtocol)
	}
	return nil
}

// CallError is a failure the peer reported for one call. It carries the peer's
// code so a caller branches on identity, not on message text.
type CallError struct {
	Method  string
	Code    int
	Message string
}

func (e *CallError) Error() string {
	return fmt.Sprintf("%s failed (%d): %s", e.Method, e.Code, e.Message)
}

// Unwrap maps the peer's code onto the sentinel a caller branches on, so a
// failure is identified by what it was, not by the peer's wording. A code no
// sentinel stands behind, or a peer that classified nothing, unwraps to nil and
// the caller falls back to errors.As on a *CodedError.
func (e *CallError) Unwrap() error {
	return e.class()
}

// class is the sentinel this code names, or nil for a class this build does not
// know.
func (e *CallError) class() error {
	switch Code(e.Code) {
	case CodeResponseTooLarge:
		return ErrResponseTooLarge
	case CodeUnknownMethod:
		return ErrNoHandler
	case CodeAlreadyRunning:
		return ErrLocked
	default:
		return nil
	}
}

type rpcMessage struct {
	Version string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func encodeRequest(id int64, method string, params any) ([]byte, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("encode params for %q: %w", method, err)
	}
	payload, err := json.Marshal(rpcMessage{Version: "2.0", ID: &id, Method: method, Params: raw})
	if err != nil {
		return nil, fmt.Errorf("encode request %q: %w", method, err)
	}
	return payload, nil
}
