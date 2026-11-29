package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/f1shsmell/flotilla/internal/remote"
)

// The remote methods live with the rest of the method table in handlers.go;
// this file is their behaviour. They hold no session surface — a client that
// wants a far session dials the far daemon through the forward itself, which
// is what keeps the remote tier side by side instead of proxied.

func (d *Daemon) remoteList() ([]remote.Status, error) {
	if d.remotes == nil {
		return nil, errNoRemoteSupport
	}
	return d.remotes.List(), nil
}

func (d *Daemon) remoteAdd(params json.RawMessage) (remote.Status, error) {
	if d.remotes == nil {
		return remote.Status{}, errNoRemoteSupport
	}
	var req remote.AddRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return remote.Status{}, fmt.Errorf("decode the remote: %w", err)
	}
	def := remote.Remote{
		Name:      req.Name,
		Target:    req.Target,
		Workspace: req.Workspace,
		Port:      req.Port,
	}
	if err := d.remotes.Add(def, req.Token); err != nil {
		return remote.Status{}, fmt.Errorf("record the remote: %w", err)
	}
	list := d.remotes.List()
	for _, status := range list {
		if status.Name == req.Name {
			return status, nil
		}
	}
	return remote.Status{Remote: def, State: remote.StateIdle}, nil
}

func (d *Daemon) remoteRemove(params json.RawMessage) error {
	if d.remotes == nil {
		return errNoRemoteSupport
	}
	var req remote.RemoveRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return fmt.Errorf("decode the removal: %w", err)
	}
	if err := d.remotes.Remove(req.Name); err != nil {
		return fmt.Errorf("remove the remote: %w", err)
	}
	return nil
}

// remoteBootstrap sets one far daemon up: find or install the binaries, start
// it for its workspace, read back the port and the token, and start watching
// it. The daemon runs this because it owns the pool the result feeds.
func (d *Daemon) remoteBootstrap(params json.RawMessage) (remote.Status, error) {
	if d.remotes == nil {
		return remote.Status{}, errNoRemoteSupport
	}
	var req remote.BootstrapRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return remote.Status{}, fmt.Errorf("decode the bootstrap request: %w", err)
	}
	def, err := d.remotes.Find(req.Name)
	if err != nil {
		return remote.Status{}, fmt.Errorf("find the remote: %w", err)
	}

	binaries := req.Binaries
	if binaries == "" {
		binaries = besideExecutable()
	}
	result, err := remote.Bootstrap(context.Background(), remote.SSH{}, remote.BootstrapConfig{
		Target:       def.Target,
		Workspace:    def.Workspace,
		Channel:      d.cfg.Channel,
		BinaryDir:    binaries,
		StartTimeout: bootstrapTimeout,
	})
	if err != nil {
		return remote.Status{}, fmt.Errorf("bootstrap %s: %w", def.Name, err)
	}
	if err := d.remotes.WriteToken(def.Name, result.Token); err != nil {
		return remote.Status{}, fmt.Errorf("record the far token: %w", err)
	}
	def.Port = result.Port
	if err := d.remotes.Set(def); err != nil {
		return remote.Status{}, fmt.Errorf("start watching %s: %w", def.Name, err)
	}

	list := d.remotes.List()
	for _, status := range list {
		if status.Name == def.Name {
			return status, nil
		}
	}
	return remote.Status{Remote: def, State: remote.StateIdle}, nil
}

// bootstrapTimeout bounds the wait for a far daemon to report its port. A
// machine that cannot start a daemon in a minute is a machine to look at.
const bootstrapTimeout = time.Minute

// besideExecutable is where a release puts the binaries the far machine may
// need: the daemon's own directory.
func besideExecutable() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Dir(exe)
}

func (d *Daemon) remoteTrust(params json.RawMessage) (remote.TrustResult, error) {
	if d.remotes == nil {
		return remote.TrustResult{}, errNoRemoteSupport
	}
	var req remote.TrustRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return remote.TrustResult{}, fmt.Errorf("decode the trust request: %w", err)
	}
	result, err := d.remotes.Trust(req.Target)
	if err != nil {
		return remote.TrustResult{}, fmt.Errorf("record the trust decision: %w", err)
	}
	return result, nil
}

// errNoRemoteSupport reports a daemon built without a remote directory, which
// is only possible when its state root could not be resolved — the far tier
// rides the same home as everything else.
var errNoRemoteSupport = fmt.Errorf("this daemon serves no remotes")

// The device methods are the pairing table as the control plane serves it: a
// pair issues a code, a remove kills it on every lane, and the phone role is
// refused all of them — a paired device does not get to pair another.
func (d *Daemon) deviceList() []remote.Device {
	return d.remotes.Devices()
}

func (d *Daemon) devicePair(params json.RawMessage) (remote.DevicePairing, error) {
	var req remote.DevicePairRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return remote.DevicePairing{}, fmt.Errorf("decode the pairing: %w", err)
	}
	_, pairing, err := d.remotes.PairDevice(req.Name)
	if err != nil {
		return remote.DevicePairing{}, fmt.Errorf("pair the device: %w", err)
	}
	d.WakeRelaySupervisor()
	return pairing, nil
}

func (d *Daemon) deviceRemove(params json.RawMessage) error {
	var req remote.DeviceIDRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return fmt.Errorf("decode the removal: %w", err)
	}
	if err := d.remotes.RemoveDevice(req.ID); err != nil {
		return fmt.Errorf("remove the device: %w", err)
	}
	d.WakeRelaySupervisor()
	return nil
}

func (d *Daemon) resetDevices() error {
	if err := d.remotes.ResetDevices(); err != nil {
		return fmt.Errorf("reset the devices: %w", err)
	}
	d.WakeRelaySupervisor()
	return nil
}
