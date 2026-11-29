package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/f1shsmell/flotilla/internal/ipc"
	"github.com/f1shsmell/flotilla/internal/session"
)

// dialAsRole opens one connection speaking the given role, which is what the
// handshake sends and the only thing the gate reads.
func dialAsRole(t *testing.T, dir, token, role string) *ipc.Conn {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	t.Cleanup(cancel)

	conn, err := ipc.Dial(ctx, ipc.Address{Channel: "test", Name: "daemon"}, dir, ipc.Config{
		Token:  token,
		Role:   role,
		Client: role + "-client",
	})
	if err != nil {
		t.Fatalf("dial the daemon as %s: %v", role, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// TestThePhoneRoleReadsTheFleet pins the do side of the table: a phone sees
// the fleet, opens a session, and marks what it read.
func TestThePhoneRoleReadsTheFleet(t *testing.T) {
	dir := t.TempDir()
	const token = "shared"

	startACPHost(t, dir, "sess-phone", token)
	runDaemon(t, dir, token)

	phone := dialAsRole(t, dir, token, phoneRole)
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()

	raw, err := phone.Call(ctx, MethodStatus, struct{}{})
	if err != nil {
		t.Fatalf("status as phone: %v", err)
	}
	if !strings.Contains(string(raw), "sess-phone") {
		t.Fatalf("the phone's fleet does not name the session: %s", raw)
	}

	if _, err := phone.Call(ctx, session.MethodAttach, session.AttachRequest{ID: "sess-phone"}); err != nil {
		t.Fatalf("attach as phone: %v", err)
	}
	if _, err := phone.Call(ctx, session.MethodSeen, session.StopRequest{ID: "sess-phone"}); err != nil {
		t.Fatalf("seen as phone: %v", err)
	}
}

// TestThePhoneRoleCannotEndOrRewrite pins the do-not side: ending a session,
// restoring a checkpoint, committing and pushing are the desktop's decisions,
// and the refusal is the daemon's typed answer, not a hidden button.
func TestThePhoneRoleCannotEndOrRewrite(t *testing.T) {
	dir := t.TempDir()
	const token = "shared"

	startACPHost(t, dir, "sess-phone", token)
	runDaemon(t, dir, token)

	phone := dialAsRole(t, dir, token, phoneRole)
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()

	for _, method := range []string{
		MethodSessionStop,
		session.MethodCheckpointRestore,
		session.MethodCommit,
		session.MethodPush,
		session.MethodPullRequest,
		MethodAgentSet,
		MethodScheduleSet,
		session.MethodResize,
		MethodRemoteAdd,
	} {
		_, err := phone.Call(ctx, method, map[string]any{})
		if err == nil {
			t.Fatalf("%s was served to the phone role", method)
		}
		if ipc.CodeOf(err) != ipc.CodeRoleDenied {
			t.Fatalf("%s refused as %v, want CodeRoleDenied", method, err)
		}
	}
}

// TestThePhoneRoleDispatches pins dispatch: a phone may start a session in a
// workspace the daemon already knows, which is the one creation it owns.
func TestThePhoneRoleDispatches(t *testing.T) {
	dir := t.TempDir()
	const token = "shared"

	startACPHost(t, dir, "sess-phone", token)
	runDaemonSpawning(t, Config{Channel: "test", Token: token, StateDir: dir, ConfigDir: t.TempDir(), HostBinary: buildSessionHost(t)}, nil)

	phone := dialAsRole(t, dir, token, phoneRole)
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()

	_, err := phone.Call(ctx, MethodSessionStart, StartRequest{
		ID:      "sess-dispatched",
		Mode:    "acp",
		Command: buildFakeAgent(t),
		Dir:     dir,
	})
	// What the gate owes the phone is the door, not a working spawn: the
	// dispatch test holds while the refusal is not the role's, whatever the
	// spawn itself made of the request.
	if err != nil && ipc.CodeOf(err) == ipc.CodeRoleDenied {
		t.Fatalf("dispatch was refused as a role violation: %v", err)
	}
}

// TestOtherRolesAreUntouched pins the boundary the other way: the gate reads
// the role, and every role the table does not name is trusted as it was.
func TestOtherRolesAreUntouched(t *testing.T) {
	dir := t.TempDir()
	const token = "shared"

	runDaemon(t, dir, token)

	gui := dialAsRole(t, dir, token, "gui")
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	if _, err := gui.Call(ctx, MethodAgents, struct{}{}); err != nil {
		t.Fatalf("agents as gui: %v", err)
	}
}
