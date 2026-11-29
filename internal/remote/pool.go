package remote

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/f1shsmell/flotilla/internal/ipc"
)

// Pool is the set of far daemons this process reaches through forwards. It
// owns one forwarder and one supervisor per configured remote, starts them as
// the address book gains a dialable remote — a port and a token on file — and
// answers for their health. It holds no method surface of the far daemons:
// clients dial the forwards themselves, which is what keeps the remote tier
// side by side instead of proxied.
type Pool struct {
	book   *Book
	logger *slog.Logger
	client string

	mu      sync.Mutex
	entries map[string]*poolEntry
	closed  bool
}

type poolEntry struct {
	remote  Remote
	forward *Forwarder
	sup     *Supervisor
}

// NewPool opens the pool over one address book. Nothing dials until Start.
func NewPool(dir string, clientName string, logger *slog.Logger) *Pool {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return &Pool{
		book:    NewBook(dir),
		logger:  logger,
		client:  clientName,
		entries: make(map[string]*poolEntry),
	}
}

// Start brings up every remote the book already holds: one that has a port
// and a token file is dialed; one that does not yet — a definition waiting on
// its bootstrap — is listed as idle rather than pretended live.
func (p *Pool) Start() {
	remotes, err := p.book.List()
	if err != nil {
		p.logger.Error("read the remote address book", "error", err)
		return
	}
	for _, r := range remotes {
		p.mu.Lock()
		closed := p.closed
		p.mu.Unlock()
		if closed {
			return
		}
		if err := p.startEntry(r); err != nil {
			p.logger.Info("remote not started", "remote", r.Name, "reason", err.Error())
		}
	}
}

// Add records a remote, writes its token, and starts watching it. A remote
// without a port is recorded and left idle: the bootstrap fills the port in
// and the pool learns it from Set.
func (p *Pool) Add(r Remote, token string) error {
	if err := p.book.Add(r); err != nil {
		return err
	}
	if err := p.writeToken(r.Name, token); err != nil {
		_ = p.book.Remove(r.Name)
		return err
	}
	if r.Port > 0 && token != "" {
		if err := p.startEntry(r); err != nil {
			return err
		}
	}
	return nil
}

// Set replaces one definition. A port that arrives — from a bootstrap, or
// from the user — starts a remote that was idle.
func (p *Pool) Set(r Remote) error {
	if err := p.book.Set(r); err != nil {
		return err
	}
	token, _ := p.readToken(r.Name)
	p.stopEntry(r.Name)
	if r.Port > 0 && token != "" {
		return p.startEntry(r)
	}
	return nil
}

// Remove takes a remote out: the forward and its supervisor stop first, then
// the definition and its token leave the book.
func (p *Pool) Remove(name string) error {
	p.stopEntry(name)
	return p.book.Remove(name)
}

// Status is one remote as a reader sees it: the definition, the link state,
// and the local address a client dials when the link is worth dialing.
type Status struct {
	Remote
	// Addr is the loopback hostport of the local end of the forward, empty
	// while the remote is idle.
	Addr  string    `json:"addr,omitempty"`
	State State     `json:"state"`
	Since time.Time `json:"since,omitempty"`
}

// List answers every remote with its link state, in name order.
func (p *Pool) List() []Status {
	remotes, err := p.book.List()
	if err != nil {
		return nil
	}
	out := make([]Status, 0, len(remotes))
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range remotes {
		snap := Status{Remote: r, State: StateIdle}
		if entry, ok := p.entries[r.Name]; ok {
			s := entry.sup.Snapshot()
			snap.State = s.State
			snap.Addr = entry.forward.Address().Addr
			snap.Since = s.Since
		}
		out = append(out, snap)
	}
	return out
}

// ForwardAddr is the local loopback hostport a client dials to reach one
// remote's daemon. An idle remote has none to give.
func (p *Pool) ForwardAddr(name string) (ipc.Address, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.entries[name]
	if !ok {
		return ipc.Address{}, fmt.Errorf("%s: %w", name, ErrNoRemote)
	}
	return entry.forward.Address(), nil
}

// Token is the far daemon's token, read from its file. It crosses the local
// pipe to a client that dials the forward itself; the pipe boundary is the
// same-user boundary the local token already lives in.
func (p *Pool) Token(name string) (string, error) {
	return p.readToken(name)
}

// Trust records a host key decision through the pool's book.
func (p *Pool) Trust(target string) (TrustResult, error) {
	return p.book.TrustHost(target)
}

// Close stops every entry. The forwards die with the daemon that owns them;
// the far daemons, like the sessions behind them, do not.
func (p *Pool) Close() {
	p.mu.Lock()
	p.closed = true
	entries := p.entries
	p.entries = make(map[string]*poolEntry)
	p.mu.Unlock()
	for name, entry := range entries {
		entry.sup.Close()
		_ = entry.forward.Close()
		p.logger.Info("remote forward closed", "remote", name)
	}
}

func (p *Pool) startEntry(r Remote) error {
	token, err := p.readToken(r.Name)
	if err != nil {
		return err
	}
	sshOpts := p.book.TrustOptions()
	forward, err := NewForwarder("flt-remote-"+r.Name, r.Target, fmt.Sprintf("127.0.0.1:%d", r.Port), sshOpts...)
	if err != nil {
		return err
	}
	sup := NewSupervisor(SupervisorConfig{
		Name:    r.Name,
		Forward: forward,
		Token:   token,
		Client:  p.client,
		Logger:  p.logger,
	})

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		sup.Close()
		_ = forward.Close()
		return errors.New("the pool is closed")
	}
	if _, exists := p.entries[r.Name]; exists {
		sup.Close()
		_ = forward.Close()
		return fmt.Errorf("%s: %w", r.Name, ErrExists)
	}
	p.entries[r.Name] = &poolEntry{remote: r, forward: forward, sup: sup}
	p.logger.Info("remote forward started", "remote", r.Name, "addr", forward.Address().String())
	return nil
}

func (p *Pool) stopEntry(name string) {
	p.mu.Lock()
	entry, ok := p.entries[name]
	if ok {
		delete(p.entries, name)
	}
	p.mu.Unlock()
	if ok {
		entry.sup.Close()
		_ = entry.forward.Close()
	}
}

func (p *Pool) writeToken(name, token string) error {
	if token == "" {
		return nil
	}
	// The same writer the local token uses: the bytes land first, the ACL
	// narrows after, and the mode is the platform's own business.
	if err := ipc.WriteTokenFile(p.book.TokenPath(name), token); err != nil {
		return fmt.Errorf("write the remote token: %w", err)
	}
	return nil
}

func (p *Pool) readToken(name string) (string, error) {
	payload, err := os.ReadFile(p.book.TokenPath(name))
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%s: no token file: %w", name, ErrNoRemote)
	}
	if err != nil {
		return "", fmt.Errorf("read the remote token: %w", err)
	}
	return trimToken(payload), nil
}

// trimToken drops the newline a token file ends with, which the writer puts
// there for the same reason the local one does.
func trimToken(payload []byte) string {
	return strings.TrimRight(string(payload), "\r\n")
}

// AddRequest is what a client sends to configure one far daemon. The token
// rides the request because it was read from a file the person chose — the
// bootstrap's read-back, or a token the far daemon's owner pasted — and it is
// written straight into the token file, ACL-restricted like the local one.
type AddRequest struct {
	Name      string `json:"name"`
	Target    string `json:"target"`
	Workspace string `json:"workspace"`
	Port      int    `json:"port,omitempty"`
	Token     string `json:"token,omitempty"`
}

// RemoveRequest names the remote to take out of the book.
type RemoveRequest struct {
	Name string `json:"name"`
}

// TrustRequest names the ssh destination whose host key a person is deciding
// about. It is a target, not a name, so a remote can be trusted before it is
// configured — the decision comes first in the flow.
type TrustRequest struct {
	Target string `json:"target"`
}

// DevicePairRequest names the device to issue a code for.
type DevicePairRequest struct {
	Name string `json:"name"`
}

// DeviceIDRequest names one device, as a removal does.
type DeviceIDRequest struct {
	ID string `json:"id"`
}

// DevicePairing is what a pair answers with: the record and the display
// material a person reads and a phone scans.
type DevicePairing struct {
	Device  Device `json:"device"`
	URI     string `json:"uri"`
	Grouped string `json:"grouped"`
}

// Devices answers the whole table, codes included: the manager page shows
// what it holds.
func (p *Pool) Devices() []Device {
	book := NewDeviceBook(p.book.dir)
	return book.List()
}

// PairDevice issues a fresh code and returns its display material.
func (p *Pool) PairDevice(name string) (Device, DevicePairing, error) {
	book := NewDeviceBook(p.book.dir)
	device, err := book.Pair(name)
	if err != nil {
		return Device{}, DevicePairing{}, err
	}
	return device, DevicePairing{Device: device, URI: PairingURI(device), Grouped: GroupedCode(device)}, nil
}

// RemoveDevice takes one code away.
func (p *Pool) RemoveDevice(id string) error {
	return NewDeviceBook(p.book.dir).Remove(id)
}

// ResetDevices clears the table.
func (p *Pool) ResetDevices() error {
	return NewDeviceBook(p.book.dir).Reset()
}

// AuthorizeDevice checks a presented code, for the lanes that speak on a
// device's behalf.
func (p *Pool) AuthorizeDevice(presented string) (Device, bool) {
	return NewDeviceBook(p.book.dir).Authorize(presented)
}

// BootstrapRequest names the remote to set up, and optionally a directory to
// install the binaries from when the far machine has none. Empty means the
// binaries beside the daemon's own executable.
type BootstrapRequest struct {
	Name     string `json:"name"`
	Binaries string `json:"binaries,omitempty"`
}

// Find returns one remote's definition, as a bootstrap asks for it before it
// dials.
func (p *Pool) Find(name string) (Remote, error) {
	return p.book.Find(name)
}

// WriteToken records one far daemon's token under its name, before the pool
// starts dials with it.
func (p *Pool) WriteToken(name, token string) error {
	return p.writeToken(name, token)
}
