// Package host runs the per-session process that owns the agent handles. It is
// the only code that ever holds a ConPTY, which is why a daemon restart does
// not cost a live session.
package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/x/xpty"

	"github.com/f1shsmell/flotilla/internal/acp"
	"github.com/f1shsmell/flotilla/internal/adapters"
	"github.com/f1shsmell/flotilla/internal/ipc"
	"github.com/f1shsmell/flotilla/internal/session"
)

// Config is everything a host needs to take a session.
type Config struct {
	// ID is the session this host owns.
	ID session.ID
	// Mode is how this session talks to its agent: a ConPTY or ACP stdio.
	Mode session.Mode
	// Token authenticates both directions of the IPC connection.
	Token string
	// StateDir holds the socket file on Unix; Windows ignores it.
	StateDir string
	// Command and Args name the agent to run under the PTY.
	Command string
	Args    []string
	// Dir is the agent's working directory, normally a session worktree.
	Dir string
	// Env is the agent's environment. Nil inherits this process's.
	Env []string
	// Channel is the release channel, reaching the agent as FLT_CHANNEL.
	Channel string
	// MCPCommand is the agent's fleet tool server; empty registers none.
	MCPCommand string
	// Parent is the session that started this one; empty for a person's session.
	Parent session.ID
	// Cols and Rows size the initial PTY. Zero falls back to 80x24.
	Cols int
	Rows int
	// Policy decides what an ACP agent may do without asking.
	Policy acp.Policy
	// PermissionWait bounds how long an ACP question waits for the client's
	// answer. Zero waits forever: a timeout proves nothing about the user's
	// intent, so refusing on one is an explicit opt-in, never a default.
	PermissionWait time.Duration
	// Adapter is the operational knowledge this agent declared: the patterns
	// that mean it is waiting for the user, how it reads a paste, and how it is
	// resumed. Zero value means the agent declared none, which is the cautious
	// path rather than a guess.
	Adapter adapters.Adapter
	// ResumeID names the ACP conversation this host reopens at launch instead
	// of starting a new one. It is the restart rebuild's mechanism: the agent
	// process is new, the conversation is not. Empty starts fresh.
	ResumeID session.ID
	// SeqBase is the host number the first update continues from; zero starts at 1.
	SeqBase uint64
	// Ctx is the parent context for the agent process. It is detached from the
	// caller's cancellation, so a daemon restart never stops an agent.
	Ctx context.Context
}

// withDefaults fills in the values a caller may leave out.
func (c Config) withDefaults() Config {
	if c.Mode == "" {
		c.Mode = session.ModePTY
	}
	if c.Cols <= 0 || c.Rows <= 0 {
		c.Cols, c.Rows = 80, 24
	}
	if c.Ctx == nil {
		c.Ctx = context.Background()
	}
	return c
}

// baseEnv is the environment this host passes to its children: the caller's
// own, or this process's when the caller named none.
func (h *Host) baseEnv() []string {
	if h.cfg.Env != nil {
		return h.cfg.Env
	}
	return os.Environ()
}

// scopeEnv tells a process started inside this session which fleet session it
// belongs to and how much autonomy that session was given. The CLI and the MCP
// server read it; an adapter's own declarations cannot override it.
func (h *Host) scopeEnv() []string {
	env := []string{
		"FLT_SESSION_ID=" + string(h.cfg.ID),
		"FLT_POLICY=" + h.cfg.Policy.String(),
	}
	if h.cfg.Channel != "" {
		env = append(env, "FLT_CHANNEL="+h.cfg.Channel)
	}
	return env
}

// withEnv lays vars over an environment, replacing the keys it already carries:
// a child that inherited another session's FLT_SESSION_ID must not keep it.
func withEnv(environ, vars []string) []string {
	replaced := make(map[string]bool, len(vars))
	for _, kv := range vars {
		if i := strings.IndexByte(kv, '='); i > 0 {
			replaced[kv[:i]] = true
		}
	}

	out := make([]string, 0, len(environ)+len(vars))
	for _, kv := range environ {
		if i := strings.IndexByte(kv, '='); i > 0 && replaced[kv[:i]] {
			continue
		}
		out = append(out, kv)
	}
	return append(out, vars...)
}

// Host is one running session: a PTY-backed agent plus the endpoint its client
// reconnects to.
type Host struct {
	cfg    Config
	log    *slog.Logger
	pty    xpty.Pty
	cmd    *exec.Cmd
	acp    *acpSession
	reg    session.Registry
	addr   ipc.Address
	donec  chan struct{}
	exitc  chan error
	stopOn sync.Once
	// closing is set as Close begins, before anything is torn down. It is what
	// lets a watcher tell "the user stopped this" from "the agent died": both
	// end with the same process gone, and only one of them is worth a warning.
	closing atomic.Bool
	// detector recognises the agent's own "waiting for you" screens. It is nil
	// for an agent that declared no patterns, which keeps the whole check off
	// the read path for every ACP session and for a terminal agent nobody
	// described.
	detector *adapters.Detector
	// screen is the visible-screen model the detector reads; it exists exactly when detector does.
	screen *screen
	// injectMu serialises structured prompt injections: two pastes
	// interleaving in one terminal would shred both.
	injectMu sync.Mutex
	// outputTick carries one token per terminal read, so a line-mode paste
	// can wait for the agent to answer before sending the next line.
	outputTick chan struct{}

	mu   sync.Mutex
	conn *ipc.Conn
	// out holds the PTY bytes a client has not seen yet: what arrived while
	// nobody was attached, and what arrived while a replay was still being
	// written. A terminal's scrollback lives in its client, so without this a
	// detach would silently start the next client on a blank screen while the
	// agent kept working.
	out []byte
	// replayConn is the client a replay is being written to, or nil when none
	// is running. While it is set, new output queues instead of racing the
	// snapshot. It is a connection rather than a bool because an attach can
	// supersede one mid-replay: the old replay must not clear the new one's
	// state or push its stale bytes into the new client's queue.
	replayConn *ipc.Conn
	// state is the session's lifecycle as this host knows it. The host is the
	// only place that can tell working from blocked: it sees the turn start,
	// the permission question go out, and the turn end. Anything it cannot
	// classify is unknown, never done.
	state session.State
	// lastActivity is the newest moment the family showed life: an agent
	// update from the parent or a child, terminal bytes either way, or a
	// lifecycle change. Reclamation reads it; nothing else does.
	lastActivity time.Time
	// family is the last work state each registered child reported. A child
	// still working keeps its host alive even after the parent's turn ended.
	family map[string]string
	// reclaiming is set when this host has agreed to close as idle. A turn
	// arriving after it is refused: the process is already leaving.
	reclaiming bool
}

// ptyBufferLimit bounds the terminal output held for the next client. It is a
// screenful's worth of scrollback, not a transcript: past this the oldest bytes
// go, because a reattach should show the recent past at a bounded cost.
const ptyBufferLimit = 256 * 1024

// sendScrollback hands the buffered terminal output to the current client on
// request. It is how a window that starts watching an already-running session
// gets the screen it missed: the host has been writing to the daemon all along,
// so only the host still has those bytes.
//
// The buffer is left in place rather than cleared here: another window may ask
// next, and the write path trims it anyway. Sending is guarded by the replay
// flag so live output cannot overtake the snapshot.
func (h *Host) sendScrollback() {
	h.mu.Lock()
	conn := h.conn
	if conn == nil || h.replayConn != nil || len(h.out) == 0 {
		h.mu.Unlock()
		return
	}
	h.replayConn = conn
	pending := h.out
	h.mu.Unlock()

	h.replayOutput(conn, pending)
}

// Start spawns the agent and publishes the host record. The host is not
// listening yet: Serve opens the endpoint.
func Start(ctx context.Context, cfg Config, reg session.Registry, log *slog.Logger) (*Host, error) {
	cfg = cfg.withDefaults()
	if cfg.ID == "" {
		return nil, fmt.Errorf("start host: empty session id: %w", session.ErrNoRecord)
	}
	if cfg.Command == "" {
		return nil, fmt.Errorf("start host %q: empty command", cfg.ID)
	}
	if !cfg.Mode.Valid() {
		return nil, fmt.Errorf("start host %q: unknown mode %q", cfg.ID, cfg.Mode)
	}

	h := &Host{
		cfg:          cfg,
		log:          log,
		reg:          reg,
		addr:         ipc.Address{Channel: string(cfg.ID), Name: "host"},
		donec:        make(chan struct{}),
		exitc:        make(chan error, 1),
		lastActivity: time.Now(),
		family:       make(map[string]string),
	}
	// Only a terminal session with declared patterns gets a detector: an ACP
	// session reports blocked itself, and an agent nobody described is not
	// guessed at.
	if cfg.Mode == session.ModePTY {
		if detector := adapters.NewDetector(cfg.Adapter.Blocked); detector.Armed() {
			h.detector = detector
			h.screen = newScreen(cfg.Cols, cfg.Rows)
		}
	}

	if cfg.Mode == session.ModeACP {
		if err := h.startACP(ctx); err != nil {
			return nil, fmt.Errorf("start the acp session: %w", err)
		}
		log.Info("session host started", "session", cfg.ID, "pid", os.Getpid(),
			"mode", string(cfg.Mode), "command", cfg.Command)
		return h, nil
	}

	ptmx, err := xpty.NewPty(cfg.Cols, cfg.Rows)
	if err != nil {
		if h.screen != nil {
			h.screen.close()
		}
		return nil, fmt.Errorf("create pty: %w", err)
	}
	h.pty = ptmx
	h.outputTick = make(chan struct{}, 1)

	// The agent's lifetime is the host's, not the caller's: a cancelled context
	// stops Serve, and Close is what stops the agent afterwards.
	cmd := exec.CommandContext(context.WithoutCancel(cfg.Ctx), cfg.Command, cfg.Args...)
	cmd.Dir = cfg.Dir
	cmd.Env = withEnv(h.baseEnv(), h.scopeEnv())

	if err := ptmx.Start(cmd); err != nil {
		_ = ptmx.Close()
		if h.screen != nil {
			h.screen.close()
		}
		return nil, fmt.Errorf("start %q on the pty: %w", cfg.Command, err)
	}
	h.cmd = cmd

	go h.pumpOutput()

	log.Info("session host started", "session", cfg.ID, "pid", os.Getpid(),
		"mode", string(cfg.Mode), "command", cfg.Command)

	return h, nil
}

// stateLocked reports the lifecycle, defaulting to unknown. A host that has not
// classified itself is not idle: idle would claim it is ready for input.
func (h *Host) stateLocked() session.State {
	if h.state == "" {
		return session.StateUnknown
	}
	return h.state
}

// setState records a lifecycle change and tells the attached client. A state
// that did not change is not announced: the UI must not repaint for nothing,
// and a duplicate would read as new activity.
func (h *Host) setState(next session.State) {
	h.mu.Lock()
	previous := h.stateLocked()
	if previous == next {
		h.mu.Unlock()
		return
	}
	h.state = next
	h.touchLocked()
	conn := h.conn
	h.mu.Unlock()

	h.log.Info("session state", "session", h.cfg.ID, "from", string(previous), "to", string(next))

	if conn == nil {
		return
	}
	// A failed notify means this client is gone; the state stays on the host
	// and the next attach reads it from Info.
	if err := conn.Notify(session.MethodState, session.StateUpdate{ID: h.cfg.ID, State: next}); err != nil {
		h.log.Debug("forward a state change failed", "session", h.cfg.ID, "err", err.Error())
	}
}

// CurrentState reports the lifecycle without touching process state.
func (h *Host) CurrentState() session.State {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stateLocked()
}

// SessionID reports the session this host holds.
func (h *Host) SessionID() session.ID { return h.cfg.ID }

// Addr reports the endpoint this host serves.
func (h *Host) Addr() ipc.Address { return h.addr }

// Done closes when the host has stopped.
func (h *Host) Done() <-chan struct{} { return h.donec }

// Serve accepts clients until ctx expires or the agent exits. A reconnect is
// just another Accept: the PTY and the agent never move.
func (h *Host) Serve(ctx context.Context) error {
	l, err := ipc.Listen(h.addr, h.cfg.StateDir)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", h.addr, err)
	}
	defer func() { _ = l.Close() }()

	// Publish only once the endpoint is listening: a record is a promise that
	// dialling it works, and a daemon that reads it must not race a startup.
	if err := h.reg.Publish(session.Record{
		ID:       h.cfg.ID,
		Endpoint: h.addr,
		PID:      os.Getpid(),
		Started:  time.Now(),
		Parent:   h.cfg.Parent,
	}); err != nil {
		return fmt.Errorf("publish the record for session %q: %w", h.cfg.ID, err)
	}
	h.log.Info("session published", "session", h.cfg.ID, "endpoint", h.addr.String())

	go func() {
		select {
		case <-ctx.Done():
			_ = l.Close()
		case <-h.donec:
			_ = l.Close()
		}
	}()

	// Both modes get a watcher. A PTY agent is reaped here because xpty owns
	// the wait; an ACP agent is waited on by the ACP layer, and this watches the
	// event that layer publishes. Without it, an agent that died would leave the
	// host serving a session that fails every prompt while its lifecycle stayed
	// at whatever it last said.
	if h.cmd != nil {
		go h.watchAgent(ctx)
	}
	if h.acp != nil {
		go h.watchACP(ctx)
	}

	for {
		nc, err := l.Accept()
		if err != nil {
			select {
			case <-h.donec:
				return nil
			case <-ctx.Done():
				return nil
			default:
			}
			return fmt.Errorf("accept on %s: %w", h.addr, err)
		}

		// The handshake runs off the loop: while it is being served the pipe has
		// no pending instance, and a client dialling in that window is told the
		// endpoint does not exist.
		go func(nc net.Conn) {
			conn, err := ipc.Serve(nc, ipc.Config{
				Token:   h.cfg.Token,
				Role:    "host",
				Session: string(h.cfg.ID),
				Handler: h.handleCall,
				OnData:  h.handleData,
			})
			if err != nil {
				h.log.Warn("rejected an ipc client", "session", h.cfg.ID, "err", err.Error())
				return
			}

			h.attach(conn)
			h.log.Info("client attached", "session", h.cfg.ID, "peer", conn.Peer())
		}(nc)
	}
}

// attach makes conn the live client, replacing any previous one. A session
// outlives a client by design, so a new attach wins without asking.
func (h *Host) attach(conn *ipc.Conn) {
	h.mu.Lock()
	previous := h.conn
	h.conn = conn

	// A terminal's scrollback lives in its client, so the bytes a returning
	// client missed are replayed. The snapshot is taken under the same lock
	// that promotes this connection, and output produced from here on queues
	// behind it: a live chunk overtaking the replay would show the past after
	// the present.
	var pending []byte
	if h.pty != nil {
		h.replayConn = conn
		pending = h.out
		h.out = nil
	}
	h.mu.Unlock()

	if previous != nil {
		previous.Close()
	}

	if h.pty != nil {
		h.replayOutput(conn, pending)
	} else {
		// Structured updates are replayed as notifications, not as bytes.
		h.replayBuffered(conn)
	}

	// The state the session is in now goes to the new client at once: waiting
	// for the next change would leave a blocked session looking idle until the
	// user answered the question that is waiting for them.
	h.notifyState(conn)
	// A question asked before this client arrived is still waiting on an answer.
	h.replayQuestions(conn)

	go func() {
		<-conn.Done()
		h.mu.Lock()
		if h.conn == conn {
			h.conn = nil
		}
		h.mu.Unlock()
		h.log.Info("client detached", "session", h.cfg.ID)
	}()
}

// notifyState sends the current lifecycle to one client.
func (h *Host) notifyState(conn *ipc.Conn) {
	state := h.CurrentState()
	if err := conn.Notify(session.MethodState, session.StateUpdate{ID: h.cfg.ID, State: state}); err != nil {
		h.log.Debug("send the state to a new client failed", "session", h.cfg.ID, "err", err.Error())
	}
}

func (h *Host) handleCall(ctx context.Context, _ *ipc.Conn, method string, params json.RawMessage) (any, error) {
	switch method {
	case session.MethodInfo:
		return h.info(), nil
	case session.MethodPrompt:
		req, err := decodeParams[session.PromptRequest](params)
		if err != nil {
			return nil, err
		}
		if err := h.beginTurn(); err != nil {
			return nil, err
		}
		if h.pty != nil {
			return h.promptPTY(ctx, req)
		}
		return h.promptACP(ctx, req)
	case session.MethodSteer:
		req, err := decodeParams[session.SteerRequest](params)
		if err != nil {
			return nil, err
		}
		return h.steer(ctx, req)
	case session.MethodCancel:
		return struct{}{}, h.cancelACP(ctx)
	case session.MethodResize:
		req, err := decodeParams[session.ResizeRequest](params)
		if err != nil {
			return nil, err
		}
		return struct{}{}, h.resize(req)
	case session.MethodPermissionReply:
		reply, err := decodeParams[session.PermissionReply](params)
		if err != nil {
			return nil, err
		}
		h.answerPermission(reply)
		return struct{}{}, nil
	case session.MethodSurface:
		return h.handleSurface()
	case session.MethodSurfaceSet:
		req, err := decodeParams[session.SurfaceSetRequest](params)
		if err != nil {
			return nil, err
		}
		return struct{}{}, h.handleSurfaceSet(ctx, req)
	case session.MethodReplay:
		h.sendScrollback()
		return struct{}{}, nil
	case session.MethodSeen:
		// Looking at finished work is the client's own business: `done` says a
		// turn ended and nobody has looked, and only the window that looked can
		// answer for itself. A host has one client and cannot tell one window
		// from another, so the daemon owns this call; a host that cleared its
		// own state would clear every other window's badge. A PTY session has
		// no lifecycle to clear at all.
		return nil, ipc.ErrNoHandler
	case session.MethodStop:
		// Stopping closes this connection too, so it runs off the handler: a
		// Close inside the call would pull the pipe out from under its own
		// reply. The caller asked for the session to end and needs no answer.
		go func() { _ = h.Close() }()
		return struct{}{}, nil
	case session.MethodReclaim:
		req, err := decodeParams[session.ReclaimRequest](params)
		if err != nil {
			return nil, err
		}
		resp := h.reclaim(req)
		if resp.Allow {
			h.log.Info("session reclaimed as idle", "session", h.cfg.ID)
			// The close races the reply it reports. A caller that loses the
			// pipe to it reads the same yes.
			go func() { _ = h.Close() }()
		}
		return resp, nil
	default:
		return nil, ipc.ErrNoHandler
	}
}

// info reports what this host holds.
func (h *Host) info() session.Info {
	cols, rows := h.cfg.Cols, h.cfg.Rows
	if h.pty != nil {
		if w, hgt, err := h.pty.Size(); err == nil {
			cols, rows = w, hgt
		}
	}

	return session.Info{
		ID:      h.cfg.ID,
		PID:     os.Getpid(),
		Mode:    string(h.cfg.Mode),
		Command: h.cfg.Command,
		Dir:     h.cfg.Dir,
		Cols:    cols,
		Rows:    rows,
		State:   h.CurrentState(),
		// Steer tells a client whether a mid-turn message can reach this turn.
		Steer: h.steerSupported(),
	}
}

// resize sizes the terminal. A structured session has no terminal to size.
func (h *Host) resize(req session.ResizeRequest) error {
	if h.pty == nil {
		return fmt.Errorf("session %q has no terminal: %w", h.cfg.ID, errWrongMode)
	}
	if req.Cols <= 0 || req.Rows <= 0 {
		return fmt.Errorf("session %q: resize to %dx%d: %w", h.cfg.ID, req.Cols, req.Rows, errBadSize)
	}
	if err := h.pty.Resize(req.Cols, req.Rows); err != nil {
		return fmt.Errorf("resize the pty: %w", err)
	}
	if h.screen != nil {
		h.screen.resize(req.Cols, req.Rows)
	}
	return nil
}

func (h *Host) handleData(_ *ipc.Conn, stream uint32, payload []byte) {
	if stream != session.StreamInput || h.pty == nil {
		return
	}

	// The state is read before the write. A prompt the agent prints in answer to
	// this input arrives on the read pump, which may turn the session blocked
	// again before this returns; clearing after the write would then overwrite a
	// fresh, correct classification with a stale "unknown".
	answered := h.detector != nil && h.CurrentState() == session.StateBlocked

	if _, err := h.pty.Write(payload); err != nil {
		h.log.Debug("write to the agent failed", "session", h.cfg.ID, "err", err.Error())
		return
	}
	h.touch()

	// The user just answered something. A blocked session that has stopped
	// printing is not proof that the agent resumed — this build cannot observe
	// that in a terminal — so it goes back to unknown rather than claiming work
	// it cannot see. Unknown is never read as complete. A prompt that arrives in
	// response re-classifies the session on the next read.
	if answered {
		h.setState(session.StateUnknown)
	}
}

// observe classifies one chunk of terminal output. The chunk feeds the screen
// model, and the detector reads the rendered screen: a declared "waiting for
// the user" pattern turns the session blocked when it is new to the screen. An
// answered prompt stays quiet while it scrolls away; absence of a match proves
// nothing — a quiet terminal session is unknown, not idle.
func (h *Host) observe(chunk []byte) {
	if h.detector == nil {
		return
	}
	if h.screen.write(chunk) {
		// A wiped screen ends the old question: forget it so a re-prompt reads
		// as new even when it is the same text.
		h.detector.Observe("")
	}
	pattern, matched := h.detector.Observe(h.screen.detectionText())
	if !matched || h.CurrentState() == session.StateBlocked {
		return
	}
	h.log.Info("session looks blocked", "session", h.cfg.ID, "pattern", pattern)
	h.setState(session.StateBlocked)
}

// Close stops the agent, removes the host record and releases its handles.
func (h *Host) Close() error {
	var errs []error

	h.stopOn.Do(func() {
		// Set before the teardown: a watcher that sees the process go has to be
		// able to tell that this host is the one that stopped it.
		h.closing.Store(true)
		close(h.donec)

		// The record goes first. It is the promise that dialling this endpoint
		// reaches a live agent, and a host on its way out keeps that promise
		// only until this moment: leaving the file behind would let a daemon
		// reattach to a session whose handles are already being released.
		if err := h.reg.Unpublish(h.cfg.ID); err != nil {
			errs = append(errs, err)
		}

		h.mu.Lock()
		conn := h.conn
		h.conn = nil
		h.mu.Unlock()
		if conn != nil {
			conn.Close()
		}

		if h.cmd != nil && h.cmd.Process != nil {
			if err := h.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				errs = append(errs, fmt.Errorf("kill the agent: %w", err))
			}
		}
		if h.pty != nil {
			if err := h.pty.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close the pty: %w", err))
			}
		}
		if h.screen != nil {
			h.screen.close()
		}
		errs = append(errs, h.closeACP()...)
	})

	return errors.Join(errs...)
}

// pumpOutput reads the PTY and pushes every chunk to the attached client. With
// no client the bytes are dropped: the agent keeps working while detached, its
// scrollback does not.
func (h *Host) pumpOutput() {
	buf := make([]byte, 32*1024)
	for {
		n, err := h.pty.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			h.observe(chunk)
			h.send(session.StreamOutput, chunk)
			select {
			case h.outputTick <- struct{}{}:
			default:
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				h.log.Debug("pty read ended", "session", h.cfg.ID, "err", err.Error())
			}
			return
		}
	}
}

func (h *Host) send(stream uint32, payload []byte) {
	h.mu.Lock()
	conn := h.conn
	// Terminal output is always copied into the replay buffer, and also sent
	// live to the attached client so the daemon's subscribers see it without
	// waiting for a replay. While a replay is being written, the live copy is
	// withheld: the replay already carries these bytes, and sending them twice
	// would make the client render them twice.
	buffered := stream == session.StreamOutput
	if buffered {
		h.bufferLocked(payload)
		h.touchLocked()
	}
	queued := buffered && h.replayConn != nil
	h.mu.Unlock()

	if conn == nil || queued {
		return
	}
	// A failed send means this client is gone. The PTY keeps running and the
	// next client attaches to the same agent.
	_ = conn.SendData(stream, payload)
}

// bufferLocked appends terminal output to the replay buffer, keeping the most
// recent bytes. h.mu must be held.
//
// Every terminal chunk is kept, whether or not a client is attached: the
// daemon's connection is not the same thing as a window watching, and a window
// that starts watching an already-running session needs the screen the agent
// produced before it looked. The buffer is bounded, so this is recent
// scrollback rather than a transcript.
// Trimming is aligned to a line break: a terminal fed half an escape sequence
// renders it as garbage, and the cost of keeping a few extra bytes is one scan
// of a buffer that is already bounded.
//
// Trimming happens in bulk, down to the point where half the limit is free
// again. Copying the whole buffer on every chunk would cost a ~256 KB memmove
// per PTY read under sustained output, which is exactly when it hurts.
func (h *Host) bufferLocked(payload []byte) {
	h.out = append(h.out, payload...)
	if len(h.out) < 2*ptyBufferLimit {
		return
	}

	over := len(h.out) - ptyBufferLimit
	start := over
	if cut := bytes.IndexByte(h.out[start:], '\n'); cut >= 0 {
		start += cut + 1
	} else {
		// No line break after the cut: every kept byte would be the tail of a
		// line whose head is gone, so keeping none is the honest choice.
		start = len(h.out)
	}

	// Copy rather than reslice: the old backing array would otherwise pin its
	// full size for the life of the session as the buffer slides forward.
	h.out = append(make([]byte, 0, len(h.out)-start), h.out[start:]...)
}

// replayOutput writes what the terminal missed to a freshly attached client.
// pending is the snapshot taken by attach; anything produced while it is being
// written is fetched afterwards and sent in order, so the client sees neither a
// gap nor a duplicate.
//
// All state changes check that conn is still the connection being replayed: an
// attach that supersedes this one must not have its replay state cleared, nor
// its queue polluted with bytes meant for a client that is gone.
func (h *Host) replayOutput(conn *ipc.Conn, pending []byte) {
	for {
		for len(pending) > 0 {
			chunk := pending
			if len(chunk) > ipc.MaxFrameSize {
				chunk = chunk[:ipc.MaxFrameSize]
			}
			if err := conn.SendData(session.StreamOutput, chunk); err != nil {
				h.abandonReplay(conn, pending)
				return
			}
			pending = pending[len(chunk):]
		}

		// Clearing the replay state under the same lock that checks the buffer
		// is what makes the handover exact: send either queues here or goes
		// straight out, never both.
		h.mu.Lock()
		if h.replayConn != conn {
			// Another client owns the replay now; its snapshot covers what this
			// one had left, so these bytes are not ours to send or restore.
			h.mu.Unlock()
			return
		}
		pending = h.out
		h.out = nil
		if len(pending) == 0 {
			h.replayConn = nil
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
	}
}

// abandonReplay gives back the bytes a failed replay could not deliver, so the
// next client is not shown a screen that starts after them. It only takes over
// state it still owns: a replay superseded by a newer attach leaves that
// attach's queue untouched.
func (h *Host) abandonReplay(conn *ipc.Conn, pending []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.replayConn != conn {
		return
	}
	h.replayConn = nil
	h.out = append(pending, h.out...)
	if over := len(h.out) - ptyBufferLimit; over > 0 {
		// Trim on a line break for the same reason bufferLocked does: a
		// terminal fed half an escape sequence renders it as garbage.
		if cut := bytes.IndexByte(h.out[over:], '\n'); cut >= 0 {
			over += cut + 1
		} else {
			over = len(h.out)
		}
		h.out = append(make([]byte, 0, len(h.out)-over), h.out[over:]...)
	}
}
