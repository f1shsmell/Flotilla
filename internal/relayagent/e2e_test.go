package relayagent

import (
	"errors"
	"strings"
	"testing"
)

// wirePair drives two sessions over nothing: each end's send is the other's
// OnMessage, which is what the handshake looks like with the transport cut
// out. The calls are synchronous, so a test that finishes its handshake had a
// correct one.
func wirePair(t *testing.T, code string) (initiator, responder *Session) {
	t.Helper()

	initiatorErr := ""
	responderErr := ""

	initiator = NewSession(RoleInitiator, code,
		func(text string, wire []byte) {
			if text != "" {
				responder.OnMessage(text, nil)
				return
			}
			responder.OnMessage("", wire)
		},
		func([]byte) {},
		func(message string) { initiatorErr = message },
	)
	responder = NewSession(RoleResponder, code,
		func(text string, wire []byte) {
			if text != "" {
				initiator.OnMessage(text, nil)
				return
			}
			initiator.OnMessage("", wire)
		},
		func([]byte) {},
		func(message string) { responderErr = message },
	)

	if err := initiator.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	if initiatorErr != "" || responderErr != "" {
		t.Fatalf("the handshake failed: initiator %q, responder %q", initiatorErr, responderErr)
	}
	if !initiator.Ready() || !responder.Ready() {
		t.Fatalf("both ends must be ready: initiator %v, responder %v", initiator.Ready(), responder.Ready())
	}
	return initiator, responder
}

func TestAHandshakeConfirmsAndCarriesFramesBothWays(t *testing.T) {
	got := make(chan string, 4)

	i, r := wirePair(t, "the-device-code")
	i.onFrame = func(frame []byte) { got <- "i:" + string(frame) }
	r.onFrame = func(frame []byte) { got <- "r:" + string(frame) }

	if err := i.SendFrame([]byte(`{"t":"hreq","id":1}`)); err != nil {
		t.Fatalf("seal from the initiator: %v", err)
	}
	if line := <-got; line != `r:{"t":"hreq","id":1}` {
		t.Fatalf("the responder read %q", line)
	}

	if err := r.SendFrame([]byte(`{"t":"hres","id":1}`)); err != nil {
		t.Fatalf("seal from the responder: %v", err)
	}
	if line := <-got; line != `i:{"t":"hres","id":1}` {
		t.Fatalf("the initiator read %q", line)
	}
}

func TestAWrongCodeFailsTheHandshakeOnBothEnds(t *testing.T) {
	inbox := make(chan string, 8)
	iErr := ""
	rErr := ""

	i := NewSession(RoleInitiator, "the-right-code",
		func(text string, _ []byte) { inbox <- text },
		func([]byte) {},
		func(message string) { iErr = message },
	)
	r := NewSession(RoleResponder, "the-wrong-code",
		func(text string, _ []byte) { i.OnMessage(text, nil) },
		func([]byte) {},
		func(message string) { rErr = message },
	)

	if err := i.Start(); err != nil {
		t.Fatal(err)
	}
	// Pump everything the initiator puts out: the hello, then the refusal,
	// which is what a real transport delivers in order.
	for drained := 0; drained < 4; drained++ {
		select {
		case text := <-inbox:
			r.OnMessage(text, nil)
		default:
			drained = 4
		}
	}
	if iErr == "" || rErr == "" {
		t.Fatalf("a wrong code must fail both ends: initiator %q, responder %q", iErr, rErr)
	}
	// The verifier says auth failed in its own words; the refused peer says
	// what it was told. Both must carry the protocol's refusal string.
	for _, message := range []string{iErr, rErr} {
		if !strings.Contains(message, "auth-failed") && message[len(message)-len(ErrAuthFailed.Error()):] != ErrAuthFailed.Error() {
			t.Fatalf("the failure must say auth failed: %q", message)
		}
	}
}

func TestAReplayedFrameIsRefused(t *testing.T) {
	key := make([]byte, 32)
	for idx := range key {
		key[idx] = byte(idx)
	}
	stream := newGcmStream(key)
	wireOne, err := stream.seal([]byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.seal([]byte("two")); err != nil {
		t.Fatal(err)
	}
	recv := newGcmStream(key)
	if _, err := recv.open(wireOne); err != nil {
		t.Fatalf("the first delivery: %v", err)
	}
	if _, err := recv.open(wireOne); !errors.Is(err, errReplay) {
		t.Fatalf("the replay answered %v, want errReplay", err)
	}
}

func TestASealedFrameBeforeReadyFailsTheSession(t *testing.T) {
	s := NewSession(RoleResponder, "code", func(string, []byte) {}, func([]byte) {}, nil)
	key := make([]byte, 32)
	stream := newGcmStream(key)
	wire, err := stream.seal([]byte("early"))
	if err != nil {
		t.Fatal(err)
	}
	s.OnMessage("", wire)
	if s.Ready() || s.state != "failed" {
		t.Fatalf("an early frame must fail the session, got state %q", s.state)
	}
}

// TestTheRoutingTokenMatchesTheProtocol pins the one derivation a relay
// sees: 128 bits, deterministic, spelled base64url.
func TestTheRoutingTokenMatchesTheProtocol(t *testing.T) {
	token := RoutingToken("a-pairing-code")
	if len(token) != 22 {
		t.Fatalf("routing token length = %d, want the 22 characters 128 bits spell", len(token))
	}
	if RoutingToken("a-pairing-code") != token {
		t.Fatal("the derivation is not deterministic")
	}
	if len(TokenHash(token)) != 64 {
		t.Fatalf("hash length = %d, want 64 hex", len(TokenHash(token)))
	}
}
