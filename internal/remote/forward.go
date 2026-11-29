package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"sync"

	"github.com/f1shsmell/flotilla/internal/ipc"
)

// ErrNoSSH reports a machine without an ssh client, which is the one
// dependency tier A cannot bootstrap around: the forward is the transport.
var ErrNoSSH = errors.New("remote: no ssh client on PATH")

// lookSSH finds the ssh binary; a test pins it to its own helper so no test
// dials a real machine.
var lookSSH = exec.LookPath

// Forwarder owns one local loopback listener for one far daemon. Every
// accepted connection is pumped over a fresh `ssh -W` subprocess, so a dead
// ssh costs the connection that was riding it, never the listener: the port a
// client holds survives a network change, and the next connection rebuilds
// only itself.
//
// The listener is ours, not ssh's: binding 127.0.0.1:0 here is what makes the
// port knowable (an `-L` bind inside ssh reports it nowhere), what keeps it
// across reconnects, and what rules out a GatewayPorts surprise binding the
// bridge to every interface.
type Forwarder struct {
	l      ipc.Listener
	target string // the ssh destination, verbatim
	remote string // hostport on the far machine
	ssh    string // the ssh binary; a test points this at its own helper
	opts   []string

	mu      sync.Mutex
	pumps   int
	failing error // the last pump failure, for the supervisor's degraded line
}

// NewForwarder binds the local end for one remote. The ssh options carry the
// host-key pinning: the managed known_hosts file is passed by the caller that
// owns the trust decision.
func NewForwarder(channel, target, remoteHostPort string, sshOpts ...string) (*Forwarder, error) {
	ssh, err := lookSSH("ssh")
	if err != nil {
		return nil, ErrNoSSH
	}
	l, err := ipc.Listen(ipc.Address{Channel: channel, Kind: ipc.TCP, Addr: "127.0.0.1:0"}, "")
	if err != nil {
		return nil, fmt.Errorf("bind the forward's local end: %w", err)
	}
	f := &Forwarder{l: l, target: target, remote: remoteHostPort, ssh: ssh, opts: sshOpts}
	go f.acceptLoop()
	return f, nil
}

// Address is the local endpoint a client dials: a loopback tcp address that
// carries the far daemon's own handshake and token from here on.
func (f *Forwarder) Address() ipc.Address { return f.l.Address() }

// Note reports the last pump failure, or nil while pumps are starting and
// riding. The supervisor reads it to say which forward is degraded.
func (f *Forwarder) Note() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failing
}

// Close stops the listener and leaves the riding pumps to end on their own:
// closing a connection mid-session is the client's loss to notice, and the
// pumps exit when their sockets do.
func (f *Forwarder) Close() error {
	f.mu.Lock()
	f.failing = errors.New("the forward is closed")
	f.mu.Unlock()
	if err := f.l.Close(); err != nil {
		return fmt.Errorf("close the forward: %w", err)
	}
	return nil
}

func (f *Forwarder) acceptLoop() {
	for {
		conn, err := f.l.Accept()
		if err != nil {
			return
		}
		go f.pump(conn)
	}
}

// pump bridges one accepted connection to one ssh subprocess. Both halves end
// together: a pump that lost its ssh closes the socket a client is reading,
// which is how a broken forward is allowed to look — a dropped connection the
// client retries, never a silent stall.
func (f *Forwarder) pump(conn net.Conn) {
	f.mu.Lock()
	f.pumps++
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.pumps--
		f.mu.Unlock()
		_ = conn.Close()
	}()

	// The context is the pump's lifetime, not a deadline: it is cancelled when
	// either half of the copy ends, and that is what stops an ssh still holding
	// the far end. A client that gives up closes its socket, and both halves
	// follow it down.
	pumpCtx, pumpCancel := context.WithCancel(context.Background())
	defer pumpCancel()
	cmd := exec.CommandContext(pumpCtx, f.ssh, f.argv()...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		f.note(err)
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		f.note(err)
		return
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		f.note(fmt.Errorf("start ssh: %w", err))
		return
	}
	// Wait runs from the start, not from the defer: on Windows the stdout pipe
	// is only closed when Wait reaps the child, and an ssh that dies at once
	// would otherwise leave the copy below reading a pipe that never ends.
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	defer func() {
		// Kill is safe on an exited process; the wait below joins it.
		_ = cmd.Process.Kill()
		<-exited
	}()

	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(stdin, conn)
		_ = stdin.Close()
		close(done)
	}()
	_, err = io.Copy(conn, stdout)
	// One half ending tears the socket down, which is what lets the other
	// half's copy return: waiting for the client to go first would deadlock
	// exactly when the far side is already gone.
	_ = conn.Close()
	<-done
	f.note(err)
	pumpCancel()
}

// argv is the ssh invocation one pump runs. `-W` is stdio forwarding: ssh
// connects to hostport on the far machine and shuttles bytes, which is exactly
// the one thing a pump needs. The destination comes last; the pinning options
// sit between so the caller's managed known_hosts is always consulted.
func (f *Forwarder) argv() []string {
	args := make([]string, 0, len(f.opts)+4)
	args = append(args, "-W", f.remote)
	args = append(args, f.opts...)
	args = append(args, f.target)
	return args
}

func (f *Forwarder) note(err error) {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, context.Canceled) ||
		errors.Is(err, net.ErrClosed) || isExitOfClosedPump(err) {
		return
	}
	f.mu.Lock()
	f.failing = err
	f.mu.Unlock()
}

// isExitOfClosedPump reports the error an ssh subprocess leaves when its
// process ends because the connection it carried ended. That is a pump doing
// its job, not a forward failing.
func isExitOfClosedPump(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit)
}
