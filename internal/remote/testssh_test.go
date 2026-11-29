package remote

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
)

// The tests need an ssh that behaves like the platform's: pumps stdio when
// asked to forward, exits when it cannot. A real ssh would need a real
// machine; the fake is a test binary re-invoking itself, which gives every
// test the same argv shape the forwarder builds for the real one.

// fakeSSHMode selects what the helper does once spawned. The empty default is
// a working pump; "exit" is an ssh that dies at once, which is how a broken
// host or a refused key shows up in the field.
const (
	fakeSSHEnv     = "FLT_TEST_FAKE_SSH"
	fakeSSHModeEnv = "FLT_TEST_FAKE_SSH_MODE"
)

// fakeSSHBinary is the path the tests hand to the forwarder as the "ssh"
// binary: this process, which TestMain turns into the helper when the
// environment is set.
func fakeSSHBinary(t interface{ Helper() }) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	return exe
}

// runFakeSSH is the helper body. argv is the forwarder's invocation: `-W
// <hostport>` then options it pins on, then the target. The target is
// ignored — the tests point -W straight at a local loopback daemon, which is
// what a real far machine's daemon is for the pump.
func runFakeSSH(argv []string) {
	remote := ""
	for i, arg := range argv {
		if arg == "-W" && i+1 < len(argv) {
			remote = argv[i+1]
		}
	}
	if remote == "" {
		fmt.Fprintln(os.Stderr, "fake ssh: no -W hostport in argv")
		os.Exit(3)
	}
	if os.Getenv(fakeSSHModeEnv) == "exit" {
		os.Exit(4)
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(context.Background(), "tcp", remote)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake ssh:", err)
		os.Exit(5)
	}
	defer func() { _ = conn.Close() }()

	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(conn, os.Stdin)
		close(done)
	}()
	_, _ = io.Copy(os.Stdout, conn)
	<-done
}

// isFakeSSH reports whether this process was spawned as the helper.
func isFakeSSH() bool { return os.Getenv(fakeSSHEnv) == "1" }

// pinFakeSSH points the package's ssh lookup at the test helper for the life
// of one test: a pool that starts entries then dials through them without
// ever touching the machine's real ssh.
func pinFakeSSH(t *testing.T) {
	t.Helper()
	original := lookSSH
	lookSSH = func(string) (string, error) { return fakeSSHBinary(t), nil }
	t.Cleanup(func() { lookSSH = original })
	// Every pump this test spawns re-executes this binary as the helper: the
	// environment is what makes it one, and an empty mode is a working pump.
	t.Setenv(fakeSSHEnv, "1")
	t.Setenv(fakeSSHModeEnv, "")
}
