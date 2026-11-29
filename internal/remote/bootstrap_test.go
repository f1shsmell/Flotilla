package remote

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// stubRunner is a far machine in memory: it answers the probe commands, the
// locate command and the read-backs, and records what was run so a test can
// pin the argv shapes. A machine that needs an install answers locate with
// nothing and accepts the copies.
type stubRunner struct {
	responses map[string]string
	failed    map[string]bool
	ran       []string
	copied    map[string]string
}

func newStubRunner() *stubRunner {
	return &stubRunner{
		responses: make(map[string]string),
		failed:    make(map[string]bool),
		copied:    make(map[string]string),
	}
}

func (s *stubRunner) Run(_ context.Context, _ string, command string) (string, error) {
	s.ran = append(s.ran, command)
	if s.failed[command] {
		return "", context.DeadlineExceeded
	}
	if out, ok := s.responses[command]; ok {
		return out, nil
	}
	return "", nil
}

func (s *stubRunner) Copy(_ context.Context, _ string, localPath string, remotePath string) error {
	s.copied[localPath] = remotePath
	return nil
}

func aBootstrapConfig(t *testing.T) BootstrapConfig {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"flt-daemon.exe", "flt-session-host.exe"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("binary"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return BootstrapConfig{
		Target:       "dev@far",
		Workspace:    `C:\srv\app`,
		Channel:      "stable",
		BinaryDir:    dir,
		StartTimeout: 5 * time.Second,
	}
}

func aWindowsMachine() *stubRunner {
	runner := newStubRunner()
	runner.responses["ver"] = "Microsoft Windows [Version 10.0.19045.0]"
	runner.responses["echo %USERPROFILE%"] = `C:\Users\dev`
	runner.responses["where flt-daemon"] = ""
	return runner
}

func TestABootstrapProbesInstallsStartsAndReadsBack(t *testing.T) {
	runner := aWindowsMachine()
	cfg := aBootstrapConfig(t)

	// The daemon reports its port once the start command ran.
	record := serveRecordPath(osWindows, `C:\Users\dev`, cfg.Workspace, "stable")
	runner.responses["type "+quoteRemote(osWindows, record)] = `{"addr":"127.0.0.1:48231"}`
	tokenPath := tokenRecordPath(osWindows, `C:\Users\dev`, "stable")
	runner.responses["type "+quoteRemote(osWindows, tokenPath)] = "far-token\n"

	result, err := Bootstrap(context.Background(), runner, cfg)
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if result.Port != 48231 {
		t.Fatalf("port = %d", result.Port)
	}
	if result.Token != "far-token" {
		t.Fatalf("token = %q", result.Token)
	}
	if !strings.Contains(result.Binary, ".flt") {
		t.Fatalf("binary = %q", result.Binary)
	}

	// The binaries were copied beside each other under the far user's home.
	for _, name := range []string{"flt-daemon.exe", "flt-session-host.exe"} {
		local := filepath.Join(cfg.BinaryDir, name)
		if _, ok := runner.copied[local]; !ok {
			t.Fatalf("%s was never copied", name)
		}
	}
}

func TestABootstrapOnAMachineWithTheDaemonSkipsTheInstall(t *testing.T) {
	runner := aWindowsMachine()
	cfg := aBootstrapConfig(t)
	runner.responses["where flt-daemon"] = `C:\tools\flt-daemon.exe`

	record := serveRecordPath(osWindows, `C:\Users\dev`, cfg.Workspace, "stable")
	runner.responses["type "+quoteRemote(osWindows, record)] = `{"addr":"127.0.0.1:49000"}`
	runner.responses["type "+quoteRemote(osWindows, tokenRecordPath(osWindows, `C:\Users\dev`, "stable"))] = "tok"

	result, err := Bootstrap(context.Background(), runner, cfg)
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if len(runner.copied) != 0 {
		t.Fatalf("a machine with the daemon was still copied to: %v", runner.copied)
	}
	if result.Binary != `C:\tools\flt-daemon.exe` {
		t.Fatalf("binary = %q", result.Binary)
	}
}

func TestABootstrapWithoutBinariesToInstallSaysSo(t *testing.T) {
	runner := aWindowsMachine()
	cfg := aBootstrapConfig(t)
	cfg.BinaryDir = ""

	_, err := Bootstrap(context.Background(), runner, cfg)
	if err == nil || !strings.Contains(err.Error(), "not beside this build") {
		t.Fatalf("want the binaries refusal, got %v", err)
	}
}

func TestABootstrapOnAMachineThatAnswersNothingSaysSo(t *testing.T) {
	cfg := aBootstrapConfig(t)

	_, err := Bootstrap(context.Background(), newStubRunner(), cfg)
	if err == nil || !strings.Contains(err.Error(), "neither uname nor ver") {
		t.Fatalf("want the probe refusal, got %v", err)
	}
}

func TestABootstrapThatNeverGetsARecordTimesOutHonest(t *testing.T) {
	runner := aWindowsMachine()
	cfg := aBootstrapConfig(t)
	cfg.StartTimeout = 50 * time.Millisecond
	// Every type answer is empty: the daemon never reports its port.

	_, err := Bootstrap(context.Background(), runner, cfg)
	if err == nil || !strings.Contains(err.Error(), "never reported its port") {
		t.Fatalf("want the record timeout, got %v", err)
	}
}

func TestThePowerShellEncodingErasesQuoting(t *testing.T) {
	command := `New-Item -ItemType Directory -Force -Path 'C:\Users\dev\.flt'`
	encoded := encodePowerShell(command)
	decoded := decodeUTF16LE(t, encoded)
	if decoded != command {
		t.Fatalf("round trip = %q", decoded)
	}
}

func decodeUTF16LE(t *testing.T, encoded string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	units := make([]uint16, 0, len(raw)/2)
	for i := 0; i+1 < len(raw); i += 2 {
		units = append(units, uint16(raw[i])|uint16(raw[i+1])<<8)
	}
	return string(utf16.Decode(units))
}

func TestASlugSeparatesWorkspacesThatShareAFolderName(t *testing.T) {
	first := slugOf(`C:\srv\app`)
	second := slugOf(`D:\projects\app`)
	if first == second {
		t.Fatalf("two different workspaces slug to %q", first)
	}
	if slugOf(`C:\srv\app`) != first {
		t.Fatal("the same workspace must slug the same way twice")
	}
	// The slug is a file name: no separator survives.
	if strings.ContainsAny(first, `/\:`) {
		t.Fatalf("slug %q is not a file name", first)
	}
}
