package daemon

import (
	"context"
	"strings"

	"github.com/f1shsmell/flotilla/internal/session"
	"github.com/f1shsmell/flotilla/internal/store"
)

// The restart rebuild is the OS-restart half of the keep-alive boundary: a
// session whose host died mid-work, whose agent speaks ACP, comes back with
// the same conversation reopened — a new process resuming, never the old one
// rising. The three disciplines hold: candidates are decided before any
// status is repaired, each rebuild walks on its own, and a session that
// cannot be rebuilt stays finished rather than pretending.
//
// Only working or blocked sessions rebuild. done and idle were finished work
// the user saw end; unknown proves nothing, and pretending it does would
// rebuild sessions nobody was waiting on.

// recoverACP rebuilds every candidate the store records, each on its own
// goroutine: a slow provider drags only its own session.
func (d *Daemon) recoverACP(ctx context.Context) {
	if d.state == nil {
		return
	}
	metas, err := d.state.TranscriptList(ctx)
	if err != nil {
		d.cfg.Log.Warn("cannot list the sessions a restart may rebuild", "err", err.Error())
		return
	}

	for _, meta := range metas {
		if !isRebuildCandidate(meta) {
			continue
		}
		// lookup takes d.mu itself; locking here too would self-deadlock a
		// non-reentrant mutex and hold the fleet hostage at startup.
		if d.lookup(session.ID(meta.ID)) != nil {
			continue
		}
		go d.rebuildOne(ctx, meta)
	}
}

func isRebuildCandidate(meta store.TranscriptMeta) bool {
	if meta.Mode != string(session.ModeACP) || meta.Command == "" {
		return false
	}
	state := strings.ToLower(meta.State)
	return state == string(session.StateWorking) || state == string(session.StateBlocked)
}

// rebuildOne respawns one session's host with the resume id and attaches the
// fleet to it. A failure leaves the session finished — the honest answer when
// an agent cannot reopen its conversation — and says why in the log.
func (d *Daemon) rebuildOne(ctx context.Context, meta store.TranscriptMeta) {
	id := session.ID(meta.ID)
	endpoint, err := d.spawn(ctx, SpawnRequest{
		Binary:     d.cfg.HostBinary,
		Session:    id,
		Mode:       session.ModeACP,
		Command:    d.agents.Resolve(meta.Command),
		Dir:        meta.Dir,
		Channel:    d.cfg.Channel,
		StateDir:   d.cfg.StateDir,
		MCPCommand: fleetBinary(d.cfg.HostBinary),
		ResumeID:   id,
	})
	if err != nil {
		d.cfg.Log.Info("a session was not rebuilt", "session", id, "err", err.Error())
		return
	}
	att, err := AttachOne(ctx, d.reg, id, d.cfg.Token, d.cfg.StateDir, d.hostHooks(id))
	if err != nil {
		d.cfg.Log.Info("a rebuilt session could not attach", "session", id, "err", err.Error())
		return
	}

	_ = endpoint

	d.mu.Lock()
	d.fleet.Attachments = append(d.fleet.Attachments, att)
	d.mu.Unlock()
	d.watch(att)
	d.cfg.Log.Info("a session resumed after the restart", "session", id)
}
