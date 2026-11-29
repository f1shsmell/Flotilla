package remote

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// stubKeyscan replaces the network side of a trust decision: ssh-keyscan
// answers with a canned known_hosts line. ssh-keygen itself stays real, so
// the file a decision writes is read back by the same tool ssh uses.
func stubKeyscan(t *testing.T, line string) {
	t.Helper()
	original := outputTool
	outputTool = func(cmd *exec.Cmd) ([]byte, error) {
		if strings.Contains(cmd.Path, "keyscan") {
			return []byte("# a banner nobody reads\n" + line + "\n"), nil
		}
		return original(cmd)
	}
	t.Cleanup(func() { outputTool = original })
}

// aHostKey builds one real known_hosts line: a throwaway ed25519 key, spelled
// the way keyscan writes it.
func aHostKey(t *testing.T, host string) string {
	t.Helper()
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	gen := exec.CommandContext(context.Background(), "ssh-keygen", "-t", "ed25519", "-f", key, "-N", "", "-q")
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate a host key: %v: %s", err, out)
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatalf("read the public key: %v", err)
	}
	fields := strings.Fields(string(pub))
	if len(fields) < 2 {
		t.Fatalf("public key = %q", pub)
	}
	return host + " " + fields[0] + " " + fields[1]
}

func TestAFirstTrustRecordsTheKeyAndTheSecondAsksNothing(t *testing.T) {
	dir := t.TempDir()
	book := NewBook(dir)
	line := aHostKey(t, "far.example.com")
	stubKeyscan(t, line)

	first, err := book.TrustHost("dev@far.example.com")
	if err != nil {
		t.Fatalf("trust: %v", err)
	}
	if first.Fingerprint == "" || !strings.HasPrefix(first.Fingerprint, "SHA256:") {
		t.Fatalf("fingerprint = %q, want a SHA256:", first.Fingerprint)
	}
	if first.Keys != 1 {
		t.Fatalf("keys = %d, want 1", first.Keys)
	}

	body, err := os.ReadFile(book.KnownHostsPath())
	if err != nil || !strings.Contains(string(body), "far.example.com") {
		t.Fatalf("the managed file does not name the host: %q, %v", body, err)
	}

	// The second decision reads the file, not the network: a machine that is
	// already trusted is not re-asked about.
	stubKeyscan(t, "")
	again, err := book.TrustHost("dev@far.example.com")
	if err != nil {
		t.Fatalf("retrust an already-trusted host: %v", err)
	}
	if again.Fingerprint != first.Fingerprint {
		t.Fatalf("fingerprint changed without a new scan: %q then %q", first.Fingerprint, again.Fingerprint)
	}
}

func TestAnUntrustedHostIsReportedAsUntrusted(t *testing.T) {
	dir := t.TempDir()
	book := NewBook(dir)

	_, trusted, err := book.Trusted("dev@far.example.com")
	if err != nil {
		t.Fatalf("trusted: %v", err)
	}
	if trusted {
		t.Fatal("an empty book trusts nobody")
	}
}

func TestTrustOptionsPinVerificationToTheManagedFile(t *testing.T) {
	dir := t.TempDir()
	book := NewBook(dir)

	opts := book.TrustOptions()
	joined := strings.Join(opts, " ")
	if !strings.Contains(joined, "StrictHostKeyChecking=yes") {
		t.Fatalf("options = %q, want strict checking", joined)
	}
	if !strings.Contains(joined, book.KnownHostsPath()) {
		t.Fatalf("options = %q, want the managed file", joined)
	}
}

func TestARetrustTakesTheOldKeyOut(t *testing.T) {
	dir := t.TempDir()
	book := NewBook(dir)
	old := aHostKey(t, "far.example.com")
	stubKeyscan(t, old)
	if _, err := book.TrustHost("dev@far.example.com"); err != nil {
		t.Fatalf("trust: %v", err)
	}

	fresh := aHostKey(t, "far.example.com")
	stubKeyscan(t, fresh)
	result, err := book.Retrust("dev@far.example.com")
	if err != nil {
		t.Fatalf("retrust: %v", err)
	}
	if result.Fingerprint == "" {
		t.Fatalf("retrust recorded no fingerprint: %+v", result)
	}

	body, err := os.ReadFile(book.KnownHostsPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), oldLineKey(old)) {
		t.Fatal("the old key is still in the managed file")
	}
	if !strings.Contains(string(body), "far.example.com") {
		t.Fatal("the new key did not land")
	}
}

// oldLineKey is the key blob of a known_hosts line, which is what survives a
// retust decision: the host name is the same before and after.
func oldLineKey(line string) string {
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return line
	}
	return fields[2]
}
