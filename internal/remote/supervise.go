package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/f1shsmell/flotilla/internal/ipc"
	"github.com/f1shsmell/flotilla/internal/session"
)

// State is the link between this machine and one far daemon, in six words the
// UI spells exactly. Degraded is the state early drafts lost: connected, but
// something behind the link is not reachable, and "which thing" is part of
// the state rather than a color.
type State string

// The six states a link holds.
const (
	StateIdle       State = "idle"
	StateConnecting State = "connecting"
	StateLive       State = "live"
	StateDegraded   State = "degraded"
	StateReconnect  State = "reconnecting"
	StateStopped    State = "stopped"
)

// Defaults for the probe loop. A half-open socket — a laptop asleep, a NAT
// entry expired — reports no error to the writer; the only honest answer is a
// round trip that must come back. Tests shrink these through the config.
const (
	keepaliveEvery = 20 * time.Second
	probeTimeout   = 10 * time.Second
	backoffStart   = 1 * time.Second
	backoffCap     = 30 * time.Second
)

// SupervisorConfig starts one watcher. Zero durations mean the defaults.
type SupervisorConfig struct {
	// Name is the remote's handle in the address book; it is what every
	// snapshot and every log line spells.
	Name string
	// Forward is the local listener the probes ride. The supervisor dials it
	// like any client: same handshake, same token.
	Forward *Forwarder
	// Token is the far daemon's token.
	Token string
	// Client names this watcher in the far daemon's logs.
	Client string
	// Logger is optional; without it, changes are silent.
	Logger *slog.Logger
	// Keepalive is how often a live link is re-proven.
	Keepalive time.Duration
	// Probe bounds one dial plus one round trip.
	Probe time.Duration
	// BackoffStart and BackoffCap shape the reconnect schedule.
	BackoffStart time.Duration
	BackoffCap   time.Duration
}

// Snapshot is one supervisor's answer at one instant: the state, how long it
// has held, and what is broken behind a degraded link.
type Snapshot struct {
	Name      string    `json:"name"`
	State     State     `json:"state"`
	Since     time.Time `json:"since"`
	Broken    []string  `json:"broken,omitempty"`
	LastError string    `json:"last_error,omitempty"`
}

// Supervisor watches one far daemon through its forward: one probe connection
// at a time, one state. It owns nothing about sessions — a client that wants
// one dials the forward itself — and its whole job is to answer "is that
// machine's daemon answering" without lying.
type Supervisor struct {
	cfg       SupervisorConfig
	keepalive time.Duration
	probe     time.Duration
	backoffLo time.Duration
	backoffHi time.Duration

	mu      sync.Mutex
	snap    Snapshot
	changed chan struct{}
	stop    chan struct{}
	done    chan struct{}
	closed  bool
}

// NewSupervisor starts watching. The first dial is immediate, and the state it
// reports before anything returns is connecting, never idle-forever: a
// configured remote is a remote being reached.
func NewSupervisor(cfg SupervisorConfig) *Supervisor {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	s := &Supervisor{
		cfg:       cfg,
		keepalive: orDefault(cfg.Keepalive, keepaliveEvery),
		probe:     orDefault(cfg.Probe, probeTimeout),
		backoffLo: orDefault(cfg.BackoffStart, backoffStart),
		backoffHi: orDefault(cfg.BackoffCap, backoffCap),
		changed:   make(chan struct{}, 1),
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
	}
	s.mu.Lock()
	s.snap = Snapshot{Name: cfg.Name, State: StateConnecting, Since: time.Now().UTC()}
	s.mu.Unlock()
	s.signal()
	go s.loop()
	return s
}

// Snapshot answers now.
func (s *Supervisor) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.snap
	if out.State == StateDegraded {
		out.Broken = append([]string(nil), s.snap.Broken...)
	}
	return out
}

// Changed fires once after every state or error change, so a watcher waits
// instead of polling.
func (s *Supervisor) Changed() <-chan struct{} { return s.changed }

// Close stops the loop and reports stopped. The forward is the owner's to
// close; the supervisor only stops proving the link.
func (s *Supervisor) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	close(s.stop)
	<-s.done
}

func orDefault(v, fallback time.Duration) time.Duration {
	if v <= 0 {
		return fallback
	}
	return v
}

func (s *Supervisor) signal() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

func (s *Supervisor) setState(state State, lastError string) {
	s.mu.Lock()
	if s.snap.State == state && s.snap.LastError == lastError {
		s.mu.Unlock()
		return
	}
	if s.snap.State != state {
		s.snap.Since = time.Now().UTC()
	}
	s.snap.State = state
	s.snap.LastError = lastError
	s.mu.Unlock()
	s.signal()
	s.cfg.Logger.Info("remote link changed", "remote", s.cfg.Name, "state", state, "error", lastError)
}

// loop is the whole state machine: dial, prove, repeat. Every path through it
// ends either back at the dial or at Close; nothing sleeps without being
// interruptible, and nothing retries without the backoff saying so.
func (s *Supervisor) loop() {
	defer close(s.done)

	backoff := s.backoffLo
	for {
		if s.prove() {
			backoff = s.backoffLo
		}

		delay := s.keepalive
		switch s.Snapshot().State {
		case StateStopped:
			return
		case StateLive, StateDegraded:
		default:
			delay = backoff
			if backoff < s.backoffHi {
				backoff *= 2
			}
		}

		select {
		case <-s.stop:
			s.setState(StateStopped, "")
			return
		case <-time.After(delay):
		}
	}
}

// prove makes one full attempt: dial through the forward, handshake with the
// token, one daemon.status round trip. A live answer moves the state to live
// or degraded — degraded when the forward itself is reporting a pump failure,
// with the forward's note as the broken line.
func (s *Supervisor) prove() bool {
	ctx, cancel := context.WithTimeout(context.Background(), s.probe)
	defer cancel()

	conn, err := ipc.Dial(ctx, s.cfg.Forward.Address(), "", ipc.Config{
		Token:  s.cfg.Token,
		Role:   "cli",
		Client: s.cfg.Client,
	})
	if err != nil {
		s.noteFailure(err)
		return false
	}
	defer conn.Close()

	_, err = conn.Call(ctx, session.MethodDaemonStatus, struct{}{})
	if err != nil {
		s.noteFailure(err)
		return false
	}

	if note := s.cfg.Forward.Note(); note != nil {
		s.mu.Lock()
		s.snap.State = StateDegraded
		s.snap.Since = time.Now().UTC()
		s.snap.Broken = []string{fmt.Sprintf("forward: %v", note)}
		s.snap.LastError = ""
		s.mu.Unlock()
		s.signal()
		return true
	}
	s.setState(StateLive, "")
	return true
}

func (s *Supervisor) noteFailure(err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, ipc.ErrConnClosed) {
		return
	}
	s.setState(StateReconnect, err.Error())
}
