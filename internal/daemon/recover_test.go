package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/f1shsmell/flotilla/internal/ipc"
	"github.com/f1shsmell/flotilla/internal/session"
	"github.com/f1shsmell/flotilla/internal/store"
)

// The restart rebuild tests seed the store with the metadata a dead session
// leaves behind — mode, command, and the lifecycle the daemon last recorded —
// and hold the recovery to what the PLAN promises: a session that was working
// on an ACP agent rebuilds with its conversation reopened; finished work stays
// finished; a PTY session never rebuilds, because PTY has no conversation to
// resume (a resume would be a fresh turn, and saying otherwise would be a lie
// the fleet cannot unsay).

func seedSession(t *testing.T, dir, id, mode, command, state string) {
	t.Helper()
	store_ := openStore(t, dir)
	if err := store_.WriteTranscriptMeta(context.Background(), store.TranscriptMeta{
		ID:      id,
		Mode:    mode,
		Command: command,
		Dir:     dir,
		State:   state,
	}); err != nil {
		t.Fatalf("seed the session: %v", err)
	}
	_ = store_.Close()
}

func TestTheRestartRebuildsAWorkingACPSession(t *testing.T) {
	// The spawned host resolves its state directory from FLT_HOME, so the
	// test points it at the same home the daemon serves.
	home := t.TempDir()
	t.Setenv("FLT_HOME", home)
	dir := filepath.Join(home, "sessions")
	const token = "shared"
	// The host reads the connection token from the home the daemon serves.
	if err := ipc.WriteTokenFile(filepath.Join(home, "token"), token); err != nil {
		t.Fatalf("write the connection token: %v", err)
	}
	rebuildID := fmt.Sprintf("rebuild-%d", time.Now().UnixNano())
	fakeAgent := buildFakeAgent(t)
	seedSession(t, dir, rebuildID, "acp", fakeAgent, "working")

	runDaemonWith(t, Config{Channel: "test", Token: token, StateDir: dir, HostBinary: buildSessionHost(t)})

	// The rebuilt session is a live fleet entry: spawned with the resume id,
	// attached, reachable.
	deadline := time.Now().Add(waitFor)
	for {
		entry := fleetEntryOf(t, dir, token, rebuildID)
		if entry != nil && entry.Reachable {
			break
		}
		if time.Now().After(deadline) {
			client := dialDaemon(t, dir, token, nil, nil)
			raw, err := client.Call(context.Background(), MethodStatus, struct{}{})
			if err != nil {
				t.Fatalf("the rebuilt session never came back reachable; status dial: %v", err)
			}
			t.Fatalf("the rebuilt session never came back reachable: %s", raw)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// The rebuilt host is a detached process that outlives this test; the
	// fleet's own stop is what ends it, so the temp directory the host still
	// holds (its log, its state) can go when the test does. The wait is for
	// the host's own unpublish, not a sleep: it ends when the process ends.
	client := dialDaemon(t, dir, token, nil, nil)
	stopCtx, stopCancel := context.WithTimeout(context.Background(), waitFor)
	defer stopCancel()
	if _, err := client.Call(stopCtx, session.MethodStop, session.StopRequest{ID: session.ID(rebuildID)}); err != nil {
		t.Fatalf("stop the rebuilt session: %v", err)
	}
	registry := session.NewRegistry(dir)
	hostDeadline := time.Now().Add(waitFor)
	for {
		if _, err := registry.Read(session.ID(rebuildID)); err != nil {
			break
		}
		if time.Now().After(hostDeadline) {
			t.Fatal("the rebuilt host never exited after its stop")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTheRestartLeavesFinishedWorkFinished(t *testing.T) {
	dir := t.TempDir()
	const token = "shared"
	seedSession(t, dir, "sess-done", "acp", buildFakeAgent(t), "done")

	startDaemonManual(t, Config{Channel: "test", Token: token, StateDir: dir, HostBinary: buildSessionHost(t)})

	registry := session.NewRegistry(dir)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := registry.Read("sess-done"); err == nil {
			t.Fatal("a finished session was rebuilt")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestTheRestartNeverRebuildsATerminalSession(t *testing.T) {
	dir := t.TempDir()
	const token = "shared"
	seedSession(t, dir, "sess-term", "pty", "cmd.exe", "working")

	startDaemonManual(t, Config{Channel: "test", Token: token, StateDir: dir, HostBinary: buildSessionHost(t)})

	registry := session.NewRegistry(dir)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := registry.Read("sess-term"); err == nil {
			t.Fatal("a PTY session was rebuilt: PTY has no conversation to resume")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func openStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	store_, err := store.Open(dir + "/state.db")
	if err != nil {
		t.Fatalf("open the state store: %v", err)
	}
	return store_
}

func fleetEntryOf(t *testing.T, dir, token, id string) *StatusEntry {
	t.Helper()
	client := dialDaemon(t, dir, token, nil, nil)
	defer client.Close()
	raw, err := client.Call(context.Background(), MethodStatus, struct{}{})
	if err != nil {
		return nil
	}
	var st Status
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil
	}
	for i := range st.Sessions {
		if string(st.Sessions[i].ID) == id {
			return &st.Sessions[i]
		}
	}
	return nil
}

// startDaemonManual runs a daemon the test stops on demand, which is what the
// restart tests need: the rebuild happens at startup, so the test must control
// when a daemon exists.
func startDaemonManual(t *testing.T, cfg Config) *Daemon {
	t.Helper()
	cfg.Log = discardLogger()
	d := New(cfg, nil)

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = d.Run(ctx)
	}()

	deadline := time.Now().Add(waitFor)
	for time.Now().Before(deadline) {
		nc, err := ipc.DialConn(ctx, d.Addr(), cfg.StateDir)
		if err == nil {
			_ = nc.Close()
			t.Cleanup(func() {
				cancel()
				select {
				case <-stopped:
				case <-time.After(waitFor):
					t.Errorf("a daemon on %q did not stop", d.Addr().String())
				}
			})
			return d
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the daemon never started listening")
	return nil
}
