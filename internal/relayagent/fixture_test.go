package relayagent

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// TestRelayKitFixtureInterop drives the real relay-kit Node fixture — copied
// beside this test with its MIT license, ws installed into a temp copy — with
// the Go agent on one end and a WebCrypto phone on the other. The handshake is
// the interop contract: the Node phone seals a JSON-RPC frame, the Go agent's
// E2E responder opens it, bridges to a fake daemon, and the sealed reply lands
// back on the phone through the relay's own splice.
//
// The fixture run verifies framing — the relay's wopen/wmsg/wclose wrapping, a
// phone hello that arrives before the agent, the agent's register — while the
// cryptography is already pinned byte-for-byte by
// TestWebCryptoVectorIsTheProtocol. The test skips with a clear message when
// node or npm are missing or ws cannot be installed.
func TestRelayKitFixtureInterop(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns real processes and installs a package")
	}
	node, nodeErr := lookPathTool("node")
	if nodeErr != nil {
		t.Skip("no node on PATH: the fixture interop needs it")
	}
	npm, npmErr := lookPathTool("npm")
	if npmErr != nil {
		npm, npmErr = lookPathTool("npm.cmd")
		if npmErr != nil {
			t.Skip("no npm on PATH: the fixture interop needs it")
		}
	}

	workdir := t.TempDir()
	for _, name := range []string{"relay-server.mjs", "relay-driver.mjs"} {
		payload, readErr := os.ReadFile(filepath.Join("testdriver", name))
		if readErr != nil {
			t.Fatalf("read the embedded %s: %v", name, readErr)
		}
		if writeErr := os.WriteFile(filepath.Join(workdir, name), payload, 0o600); writeErr != nil {
			t.Fatalf("write %s: %v", name, writeErr)
		}
	}

	installCtx, installCancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer installCancel()
	install := exec.CommandContext(installCtx, npm, "install", "ws", "--no-audit", "--no-fund")
	install.Dir = workdir
	if out, installErr := install.CombinedOutput(); installErr != nil {
		t.Skipf("npm install ws failed (network unavailable?): %v: %s", installErr, strings.TrimSpace(string(out)))
	}

	const code = "interop-pairing-code"
	request := `{"jsonrpc":"2.0","id":1,"method":"daemon.status"}`
	reply := `{"jsonrpc":"2.0","id":1,"result":{"sessions":[]}}`
	daemon := newFakeDaemon([]byte(reply))

	// The driver starts the fixture relay, prints PORT=<n>, then speaks for
	// the phone: CODE registers it, SEAL sends one E2E frame, and every agent
	// frame comes back on stdout as AGENT Frame <b64>.
	driver := exec.CommandContext(installCtx, node, "relay-driver.mjs")
	driver.Dir = workdir
	stdout, err := driver.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := driver.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := driver.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := driver.Start(); err != nil {
		t.Fatalf("start the driver: %v", err)
	}
	t.Cleanup(func() { _ = driver.Process.Kill(); _, _ = driver.Process.Wait() })
	go drainLines(t, "driver-stderr", stderr)

	lines := make(chan string, 64)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			t.Logf("driver: %s", scanner.Text())
			lines <- scanner.Text()
		}
	}()
	readLine := func(prefix string, within time.Duration) (string, error) {
		deadline := time.Now().Add(within)
		for {
			select {
			case line := <-lines:
				if strings.HasPrefix(line, prefix) {
					return line, nil
				}
			case <-time.After(time.Until(deadline)):
				return "", fmt.Errorf("no %q line in %v", prefix, within)
			}
		}
	}

	portLine, err := readLine("PORT=", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	relayPort := strings.TrimPrefix(portLine, "PORT=")
	relayURL := fmt.Sprintf("ws://127.0.0.1:%s", relayPort)

	// The agent dials the fixture relay exactly the way production does:
	// outbound websocket, token hash in the query, register, tunnels wrapped.
	agent := NewAgent([]DeviceCredential{{Name: "pixel 9", Code: code}},
		func(ctx context.Context, tokenHash string) (*websocket.Conn, error) {
			u := relayURL + "/agent?th=" + tokenHash
			dialer := websocket.Dialer{}
			conn, resp, dialErr := dialer.DialContext(ctx, u, nil)
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			return conn, dialErr
		},
		func(context.Context) (DaemonConn, error) { return daemon, nil },
		nil)
	agentCtx, agentCancel := context.WithCancel(context.Background())
	defer agentCancel()
	go agent.Run(agentCtx)

	// The phone registers through the driver and handshakes as initiator.
	writeLine := func(line string) error {
		_, writeErr := stdin.Write([]byte(line + "\n"))
		return writeErr
	}
	if err := writeLine("CODE " + code); err != nil {
		t.Fatal(err)
	}
	if _, err := readLine("AGENT HandshakeConfirmed", 15*time.Second); err != nil {
		t.Fatalf("the handshake through the relay never confirmed: %v", err)
	}

	// The phone seals one JSON-RPC request; the Go agent's bridge opens it,
	// calls the fake daemon, and the sealed reply comes back through the same
	// relay splice.
	sealed := base64.StdEncoding.EncodeToString([]byte(request))
	if err := writeLine("SEAL " + sealed); err != nil {
		t.Fatal(err)
	}

	daemon.mu.Lock()
	got := len(daemon.received)
	daemon.mu.Unlock()
	deadline := time.Now().Add(15 * time.Second)
	for got == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		daemon.mu.Lock()
		got = len(daemon.received)
		daemon.mu.Unlock()
	}
	if got == 0 {
		t.Fatal("the sealed request never reached the fake daemon")
	}
	daemon.mu.Lock()
	received := daemon.received[0]
	daemon.mu.Unlock()
	if string(received) != request {
		t.Fatalf("the daemon read %s", received)
	}

	frameLine, err := readLine("AGENT Frame", 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	plain, decodeErr := base64.StdEncoding.DecodeString(strings.TrimPrefix(frameLine, "AGENT Frame "))
	if decodeErr != nil {
		t.Fatalf("the reply frame does not decode: %v", decodeErr)
	}
	if string(plain) != reply {
		t.Fatalf("the phone read %s", plain)
	}
}

func lookPathTool(name string) (string, error) { return exec.LookPath(name) }

func drainLines(t *testing.T, label string, pipe interface{ Read([]byte) (int, error) }) {
	t.Helper()
	scanner := bufio.NewScanner(pipe)
	for scanner.Scan() {
		t.Logf("%s: %s", label, scanner.Text())
	}
}
