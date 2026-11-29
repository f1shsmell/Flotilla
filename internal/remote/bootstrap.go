package remote

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"
)

// Bootstrap is how a far daemon comes to exist: find or install flt on the
// machine, start one daemon for the workspace with a loopback tcp door, and
// read back the port and the token it chose. The design's hard rules hold
// throughout: the token never rides an argument list, the far daemon binds
// loopback only, and the paths a remote spells are never fed back through a
// local spelling.

var (
	// ErrBootstrap reports a machine this build could not set up, with the
	// step that failed as its text.
	ErrBootstrap = errors.New("remote: bootstrap failed")
	// ErrNoBinaries reports a bootstrap that has nothing to install: the
	// binaries beside this build's own executable are what a release ships.
	ErrNoBinaries = errors.New("remote: the daemon binaries are not beside this build")
	// ErrNoServeRecord reports a remote daemon that never wrote its port, or
	// wrote one this build cannot read.
	ErrNoServeRecord = errors.New("remote: the far daemon never reported its port")
)

// SSHRunner runs one command on one far machine and returns its stdout. The
// real runner is ssh; a test pins its own, because a unit test that dialed a
// real second machine would not be a unit test.
type SSHRunner interface {
	Run(ctx context.Context, target string, command string) (string, error)
	// Copy places one local file on the far machine, spelling the destination
	// the far machine's own way.
	Copy(ctx context.Context, target string, localPath string, remotePath string) error
}

// SSH is the real runner: a subprocess per command, arguments passed the way
// ssh passes them.
type SSH struct{}

// Run runs one command through ssh. The command is one string the far shell
// will read; everything in it comes from this build, never from user input
// except the target itself, which ssh parses.
func (SSH) Run(ctx context.Context, target string, command string) (string, error) {
	ssh, err := lookSSH("ssh")
	if err != nil {
		return "", ErrNoSSH
	}
	cmd := exec.CommandContext(ctx, ssh, "-o", "BatchMode=yes", target, command)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("run on %s: %w", target, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Copy places one local file with scp, into a directory that already exists.
func (SSH) Copy(ctx context.Context, target string, localPath string, remotePath string) error {
	scp, err := lookSSH("scp")
	if err != nil {
		return fmt.Errorf("%w (scp, like ssh, is part of the platform's OpenSSH)", ErrNoSSH)
	}
	cmd := exec.CommandContext(ctx, scp, "-q", localPath, target+":"+remotePath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: scp %s: %w: %s", ErrBootstrap, remotePath, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// BootstrapConfig is one attempt to set a remote up.
type BootstrapConfig struct {
	// Target is the ssh destination; Workspace is the directory the far
	// daemon serves, spelled the far machine's way.
	Target    string
	Workspace string
	// Channel names the far daemon's state root, so a preview remote does not
	// share files with a stable one.
	Channel string
	// BinaryDir holds the binaries this build would install, when the far
	// machine has none: flt-daemon and flt-session-host, as a release ships
	// them beside each other.
	BinaryDir string
	// StartTimeout bounds the wait for the serve record after the start
	// command returns. A daemon that has not reported its port in that time
	// has failed to start, and saying so beats waiting forever.
	StartTimeout time.Duration
}

// BootstrapResult is what a successful bootstrap learned.
type BootstrapResult struct {
	// Port is the loopback port the far daemon bound.
	Port int
	// Token is the far daemon's token, read from its file.
	Token string
	// Binary is where the far daemon's executable ended up, empty when the
	// machine already had one.
	Binary string
}

// Bootstrap sets one remote up. The steps are ordered, and a failure names
// the step: probe the machine, find or install the binaries, start a daemon
// for the workspace, read back its port and its token.
func Bootstrap(ctx context.Context, runner SSHRunner, cfg BootstrapConfig) (BootstrapResult, error) {
	os, err := probeOS(ctx, runner, cfg.Target)
	if err != nil {
		return BootstrapResult{}, err
	}
	home, err := probeHome(ctx, runner, cfg.Target, os)
	if err != nil {
		return BootstrapResult{}, err
	}

	binary, err := locateBinary(ctx, runner, cfg.Target, os)
	if err != nil {
		return BootstrapResult{}, err
	}
	hostBinary := ""
	if binary == "" {
		if cfg.BinaryDir == "" {
			return BootstrapResult{}, ErrNoBinaries
		}
		binary, hostBinary, err = installBinaries(ctx, runner, cfg, os, home)
		if err != nil {
			return BootstrapResult{}, err
		}
	}

	record := serveRecordPath(os, home, cfg.Workspace, cfg.Channel)
	tokenPath := tokenRecordPath(os, home, cfg.Channel)
	if err := startDaemon(ctx, runner, cfg, os, binary, hostBinary, record, tokenPath); err != nil {
		return BootstrapResult{}, err
	}

	port, err := waitServeRecord(ctx, runner, cfg.Target, os, record, cfg.StartTimeout)
	if err != nil {
		return BootstrapResult{}, err
	}
	token, err := runner.Run(ctx, cfg.Target, readCommand(os, tokenPath))
	if err != nil || strings.TrimSpace(token) == "" {
		return BootstrapResult{}, fmt.Errorf("%w: read the far token: %w", ErrBootstrap, err)
	}
	return BootstrapResult{Port: port, Token: strings.TrimSpace(token), Binary: binary}, nil
}

// kindOS is what the probe decided the far machine runs.
type kindOS string

const (
	osWindows kindOS = "windows"
	osUnix    kindOS = "unix"
)

// probeOS asks the machine what it runs. The question is cheap and answered
// by whatever shell the platform's OpenSSH starts: uname on unix, ver on
// Windows cmd. Neither answers on the other, and neither answer is guessed.
func probeOS(ctx context.Context, runner SSHRunner, target string) (kindOS, error) {
	if out, err := runner.Run(ctx, target, "uname -s"); err == nil && out != "" {
		return osUnix, nil
	}
	if out, err := runner.Run(ctx, target, "ver"); err == nil && strings.Contains(strings.ToLower(out), "microsoft") {
		return osWindows, nil
	}
	return "", fmt.Errorf("%w: probe %s: the machine answered neither uname nor ver", ErrBootstrap, target)
}

// probeHome asks for the far machine's own home directory, spelled its own
// way. The path travels back to the far machine verbatim and is never opened
// by this build, which is what keeps SFTP and native spellings apart.
func probeHome(ctx context.Context, runner SSHRunner, target string, os kindOS) (string, error) {
	var command string
	switch os {
	case osWindows:
		command = "echo %USERPROFILE%"
	default:
		command = "echo $HOME"
	}
	home, err := runner.Run(ctx, target, command)
	if err != nil || strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("%w: probe the far home directory: %w", ErrBootstrap, err)
	}
	return strings.TrimSpace(home), nil
}

// locateBinary finds a daemon the machine already has. The probe answers with
// a path or nothing; an error finding nothing is not a failure, it is the
// reason an install happens.
func locateBinary(ctx context.Context, runner SSHRunner, target string, os kindOS) (string, error) {
	var command string
	switch os {
	case osWindows:
		command = "where flt-daemon"
	default:
		command = "command -v flt-daemon"
	}
	// The error is deliberately dropped: a failed locate reads as "not
	// installed", which is exactly the reason an install happens next. The
	// install's own answer is what reports a broken machine.
	out, _ := runner.Run(ctx, target, command)
	return out, nil
}

// installBinaries copies this build's own binaries into a directory the far
// machine's user owns, creating it first. The copy is two files: the daemon
// and the host it spawns.
func installBinaries(ctx context.Context, runner SSHRunner, cfg BootstrapConfig, os kindOS, home string) (string, string, error) {
	suffix := ""
	if os == osWindows {
		suffix = ".exe"
	}
	// The local spellings are this machine's; the remote ones are the far
	// machine's. path is not used for the local side, because a Windows path
	// built with forward slashes would not stat.
	daemonLocal := filepath.Join(cfg.BinaryDir, "flt-daemon"+suffix)
	hostLocal := filepath.Join(cfg.BinaryDir, "flt-session-host"+suffix)
	for _, local := range []string{daemonLocal, hostLocal} {
		if _, err := osStat(local); err != nil {
			return "", "", fmt.Errorf("%w: %s is not beside this build", ErrNoBinaries, path.Base(local))
		}
	}

	dir := installDir(os, home)
	if _, err := runner.Run(ctx, cfg.Target, makeDirCommand(os, dir)); err != nil {
		return "", "", fmt.Errorf("%w: create %s: %w", ErrBootstrap, dir, err)
	}
	daemonRemote := path.Join(dir, "flt-daemon"+suffix)
	hostRemote := path.Join(dir, "flt-session-host"+suffix)
	if err := runner.Copy(ctx, cfg.Target, daemonLocal, quoteRemote(os, daemonRemote)); err != nil {
		return "", "", fmt.Errorf("copy the daemon: %w", err)
	}
	if err := runner.Copy(ctx, cfg.Target, hostLocal, quoteRemote(os, hostRemote)); err != nil {
		return "", "", fmt.Errorf("copy the host: %w", err)
	}
	return daemonRemote, hostRemote, nil
}

// startDaemon starts the far daemon detached from the ssh session that
// started it, with the door on loopback and the record where the read-back
// looks. The token never appears in any argument: the daemon makes its own,
// in its own token file, and the read-back fetches that.
func startDaemon(ctx context.Context, runner SSHRunner, cfg BootstrapConfig, os kindOS, binary, hostBinary, record, tokenPath string) error {
	_ = tokenPath
	dir := path.Dir(record)
	flags := fmt.Sprintf(
		"--channel %s --tcp-addr 127.0.0.1:0 --serve-record %s --host-binary %s",
		cfg.Channel, quoteRemote(os, record), quoteRemote(os, hostBinary),
	)
	var command string
	switch os {
	case osWindows:
		// PowerShell's EncodedCommand erases cmd's quoting rules instead of
		// fighting them: base64 of UTF-16LE is the one spelling no shell
		// second-guesses. Start-Process detaches; the ssh session's end is
		// not the daemon's end.
		ps := fmt.Sprintf(
			"New-Item -ItemType Directory -Force -Path '%s' | Out-Null; Start-Process -WindowStyle Hidden -FilePath '%s' -ArgumentList '%s'",
			dir, binary, flags,
		)
		command = "powershell -NoProfile -EncodedCommand " + encodePowerShell(ps)
	default:
		command = fmt.Sprintf(
			"mkdir -p '%s' && nohup sh -c \"exec '%s' %s\" >/dev/null 2>&1 &",
			dir, binary, flags,
		)
	}
	if _, err := runner.Run(ctx, cfg.Target, command); err != nil {
		return fmt.Errorf("%w: start the far daemon: %w", ErrBootstrap, err)
	}
	return nil
}

// waitServeRecord reads the record back until it appears or the budget ends.
// A start command returning is not a daemon listening; the record is.
func waitServeRecord(ctx context.Context, runner SSHRunner, target string, os kindOS, record string, within time.Duration) (int, error) {
	deadline := time.Now().Add(within)
	var lastErr error
	for {
		out, err := runner.Run(ctx, target, readCommand(os, record))
		if err == nil && strings.TrimSpace(out) != "" {
			var rec struct {
				Addr string `json:"addr"`
			}
			if jsonErr := json.Unmarshal([]byte(strings.TrimSpace(out)), &rec); jsonErr == nil {
				port := portOfAddr(rec.Addr)
				if port > 0 {
					return port, nil
				}
			}
			lastErr = fmt.Errorf("the serve record reads %q", strings.TrimSpace(out))
		} else if err != nil {
			lastErr = err
		}

		if time.Now().After(deadline) {
			return 0, fmt.Errorf("%w: %w", ErrNoServeRecord, lastErr)
		}
		sleepBudget(ctx, time.Second)
	}
}

// sleepBudget waits out one poll, interruptibly: a context that ended ends
// the wait.
func sleepBudget(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func readCommand(os kindOS, path string) string {
	switch os {
	case osWindows:
		return "type " + quoteRemote(os, path)
	default:
		return "cat " + quoteRemote(os, path)
	}
}

func makeDirCommand(os kindOS, dir string) string {
	switch os {
	case osWindows:
		return "mkdir " + quoteRemote(os, dir)
	default:
		return "mkdir -p " + quoteRemote(os, dir)
	}
}

func installDir(os kindOS, home string) string {
	cleaned := strings.TrimSuffix(home, "/")
	cleaned = strings.TrimSuffix(cleaned, "\\")
	return cleaned + string(sepOf(os)) + ".flt" + string(sepOf(os)) + "bin"
}

func serveRecordPath(os kindOS, home, workspace, channel string) string {
	return installStateDir(os, home, channel) + string(sepOf(os)) + slugOf(workspace) + ".serve.json"
}

func tokenRecordPath(os kindOS, home, channel string) string {
	return installStateDir(os, home, channel) + string(sepOf(os)) + "token"
}

func installStateDir(os kindOS, home, channel string) string {
	name := "Flotilla"
	if channel == "preview" {
		name = "FlotillaPreview"
	}
	if os == osWindows {
		return home + string(sepOf(os)) + "AppData" + string(sepOf(os)) + "Local" + string(sepOf(os)) + name
	}
	return home + string(sepOf(os)) + ".local" + string(sepOf(os)) + "state" + string(sepOf(os)) + name
}

func sepOf(os kindOS) rune {
	if os == osWindows {
		return '\\'
	}
	return '/'
}

// quoteRemote wraps a path for the far shell. Windows cmd reads double
// quotes; unix shells read single ones, which also stop a path from being
// read as a command.
func quoteRemote(os kindOS, p string) string {
	if os == osWindows {
		return `"` + p + `"`
	}
	return `'` + strings.ReplaceAll(p, `'`, `'\''`) + `'`
}

// encodePowerShell spells a command the way -EncodedCommand reads it: base64
// of UTF-16LE. The encoding exists so cmd's quoting rules are erased, not
// solved.
func encodePowerShell(command string) string {
	encoded := utf16.Encode([]rune(command))
	bytes := make([]byte, 0, len(encoded)*2)
	for _, unit := range encoded {
		bytes = append(bytes, byte(unit), byte(unit>>8))
	}
	return base64.StdEncoding.EncodeToString(bytes)
}

func portOfAddr(addr string) int {
	cut := strings.LastIndex(addr, ":")
	if cut < 0 {
		return 0
	}
	port := 0
	for _, c := range addr[cut+1:] {
		if c < '0' || c > '9' {
			return 0
		}
		port = port*10 + int(c-'0')
	}
	return port
}

func osStat(path string) (os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	return info, nil
}

// slugOf names one workspace's files on disk: a readable prefix and a hash of
// the whole path, so two workspaces that share a folder name never share a
// record file.
func slugOf(workspace string) string {
	normalized := strings.ReplaceAll(strings.ReplaceAll(workspace, "\\", "/"), " ", "-")
	prefix := []rune(normalized)
	for i, r := range prefix {
		if !isSlugRune(r) {
			prefix = prefix[:i]
			break
		}
	}
	if len(prefix) > 24 {
		prefix = prefix[:24]
	}
	base := strings.ToLower(string(prefix))
	if base == "" {
		base = "workspace"
	}
	sum := uint64(1469598103934665603)
	for _, b := range []byte(normalized) {
		sum ^= uint64(b)
		sum *= 1099511628211
	}
	return fmt.Sprintf("%s-%016x", base, sum)
}

func isSlugRune(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		return true
	}
	return false
}
