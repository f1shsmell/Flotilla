package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/f1shsmell/flotilla/internal/remote"
)

// The relay agent is a separate process by design: it registers with the relay
// over an outbound websocket, answers phones' handshakes, and bridges their
// tunnels to this daemon as Role "phone" clients. The daemon pulls it up when
// a device is paired and supervises it with the session host's own parenting
// discipline — a crash is restarted with backoff, and the agent's death is
// never this daemon's death. When no device is paired, or the last pairing is
// removed, no agent runs: an empty device table means there is nothing to
// serve, and pretending otherwise would register a lane no phone can use.

// relayAgentStartDelay is how long the supervisor waits before the first
// spawn, so a burst of pairing writes settles before a process is launched.
const relayAgentStartDelay = 2 * time.Second

// relayAgentBackoffStart and relayAgentBackoffCap shape the restart schedule
// for an agent that keeps dying. A successful stretch resets the backoff.
const (
	relayAgentBackoffStart = 5 * time.Second
	relayAgentBackoffCap   = 2 * time.Minute
)

// relayAgentBinary looks for the agent beside this daemon, the way a release
// ships it. Empty means this build does not carry one, which is the honest
// answer of a source tree without a built agent.
func relayAgentBinary() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	dir := filepath.Dir(exe)
	for _, name := range []string{"flt-relay-agent", "flt-relay-agent.exe"} {
		candidate := filepath.Join(dir, name)
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

// relaySupervisor owns the relay agent's process. One at a time, restarted
// with backoff while devices are paired, stopped when they are not.
type relaySupervisor struct {
	binary string
	log    *slog.Logger
	book   *remote.DeviceBook
	resume chan struct{}
	// spawn runs one agent process until it exits; a test injects its own so
	// the supervisor's scheduling is held without real children.
	spawn   func(ctx context.Context) error
	mu      sync.Mutex
	stopped bool
	running bool
}

// startRelaySupervisor begins watching the pairing table. The spawn itself is
// deferred: pairing happens in bursts, and a process per keystroke would be
// noise.
func (d *Daemon) startRelaySupervisor(ctx context.Context) {
	binary := relayAgentBinary()
	if binary == "" {
		d.cfg.Log.Debug("no relay agent beside this build; the far lane stays dark")
		return
	}

	sup := &relaySupervisor{
		binary: binary,
		log:    d.cfg.Log,
		book:   remote.NewDeviceBook(d.cfg.RemoteDir),
		resume: make(chan struct{}, 1),
		spawn:  spawnRelayAgent(binary),
	}
	d.relaySup = sup

	d.background.Add(1)
	go func() {
		defer d.background.Done()
		sup.loop(ctx)
	}()
}

// WakeRelaySupervisor asks the supervisor to re-read the pairing table: a pair
// or a removal changes whether an agent should be running.
func (d *Daemon) WakeRelaySupervisor() {
	if d.relaySup == nil {
		return
	}
	select {
	case d.relaySup.resume <- struct{}{}:
	default:
	}
}

// loop is the supervisor's whole life: wait for a reason, run the agent while
// there is a reason, repeat. Devices paired = run; none paired = idle.
func (s *relaySupervisor) loop(ctx context.Context) {
	backoff := relayAgentBackoffStart
	for {
		if ctx.Err() != nil {
			return
		}
		devices := s.book.List()
		if len(devices) == 0 {
			// Nothing to serve. Wait for the pairing table to change.
			select {
			case <-ctx.Done():
				return
			case <-s.resume:
			case <-time.After(time.Minute):
			}
			continue
		}

		s.log.Info("starting the relay agent", "devices", len(devices))
		err := s.runAgent(ctx)
		if ctx.Err() != nil {
			return
		}
		delay := backoff
		switch {
		case err != nil:
			s.log.Warn("the relay agent exited", "err", err.Error())
			if backoff < relayAgentBackoffCap {
				backoff *= 2
			}
		default:
			// A clean stop resets the schedule: the next death starts from
			// the short delay again.
			backoff = relayAgentBackoffStart
		}
		select {
		case <-ctx.Done():
			return
		case <-s.resume:
		case <-time.After(delay):
		}
	}
}

// spawnRelayAgent is the real spawn: a detached child whose lifetime is its
// own, killed when the daemon's process group goes down.
func spawnRelayAgent(binary string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		cmd := exec.CommandContext(ctx, binary)
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		setDetached(cmd)
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("start the relay agent: %w", err)
		}
		waitErr := make(chan error, 1)
		go func() { waitErr <- cmd.Wait() }()
		select {
		case err := <-waitErr:
			return err
		case <-ctx.Done():
			// The daemon is going down; the agent is its child and dies with
			// the process group the spawn put it in.
			_ = cmd.Process.Kill()
			return nil
		}
	}
}

// runAgent runs one agent turn under the supervisor's own accounting.
func (s *relaySupervisor) runAgent(ctx context.Context) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.running = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()

	return s.spawn(ctx)
}
