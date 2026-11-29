package daemon

import (
	"fmt"

	"github.com/f1shsmell/flotilla/internal/ipc"
	"github.com/f1shsmell/flotilla/internal/session"
)

// The role gate is the far tier's permission boundary, decided here and not by
// the client's good manners. A paired device's credentials are weaker than the
// machine's own user: it watches, annotates, answers and dispatches, and the
// destructive and outward-facing operations stay desktop's.
//
// The table ships before the first connection that needs it. A role this build
// does not gate reads as trusted — "daemon", "host", "cli" and "gui" all are —
// so a new role must land in this table in the same commit that introduces it,
// or it silently inherits every method.

// phoneRole is the role a paired device speaks on the handshake. The relay
// agent dials the local daemon with it on the phone's behalf.
const phoneRole = "phone"

// phoneAllowed is the whole surface a phone may call, read side by side with
// the design's do list: see the fleet, open a session, send and steer a
// message, answer a permission question, cancel a turn, mark what it read,
// read a diff and its comments, read a checkpoint list, and dispatch — start a
// session in a workspace the daemon already knows. Everything else — ending a
// session, restoring a checkpoint, committing, pushing, opening a PR, driving
// a terminal, touching switches, schedules or the far tier's book — is
// refused, and the refusal is typed, not a missing button.
var phoneAllowed = map[string]bool{
	MethodStatus:                  true,
	MethodAgents:                  true,
	MethodSessionStart:            true, // dispatch: a session in an existing workspace
	session.MethodAttach:          true,
	session.MethodInfo:            true,
	session.MethodPrompt:          true,
	session.MethodCancel:          true,
	session.MethodSteer:           true,
	session.MethodQueue:           true,
	session.MethodQueueAdd:        true,
	session.MethodSeen:            true,
	session.MethodHistory:         true,
	session.MethodDiff:            true,
	session.MethodCommentList:     true,
	session.MethodCommentAdd:      true,
	session.MethodCheckpointList:  true,
	session.MethodPermissionReply: true,
}

// roleGate refuses a method the peer's role may not call. A nil peer — a raw
// caller that never went through a handshake — reads as trusted, which is what
// the tests that call the service layer directly rely on.
func (d *Daemon) roleGate(peer *ipc.Conn, method string) error {
	if peer == nil {
		return nil
	}
	if peer.Peer() != phoneRole {
		return nil
	}
	if phoneAllowed[method] {
		return nil
	}
	denied := ipc.Class(
		fmt.Errorf("the %s role may not call %s", phoneRole, method),
		ipc.CodeRoleDenied,
	)
	return fmt.Errorf("%s: %w", method, denied)
}
