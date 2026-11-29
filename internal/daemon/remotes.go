package daemon

import (
	"encoding/json"
	"fmt"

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
