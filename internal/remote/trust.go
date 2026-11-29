package remote

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Trust is the host-key decision for one machine, recorded in the book's
// managed known_hosts. The system's own file stays the read-only reference;
// this file is the one whose change is this build's decision, and the one ssh
// is pinned to on every connection. First trust is a person's decision; every
// later connection is checked against it, and a change is a refusal with an
// explicit path back.

var (
	// ErrUntrusted reports a host the book has no key for: the first
	// connection needs a person, and there is no default answer to that.
	ErrUntrusted = errors.New("remote: host key is not trusted yet")
	// ErrNotTrusted reports a trust request that failed, leaving the file as
	// it was.
	ErrNotTrusted = errors.New("remote: the host key could not be recorded")
)

var (
	lookSSHTool = exec.LookPath
	outputTool  = func(cmd *exec.Cmd) ([]byte, error) { return cmd.Output() }
)

// TrustResult is what a trust decision recorded.
type TrustResult struct {
	// Host is the key's host as the managed file spells it.
	Host string `json:"host"`
	// Fingerprint is the first key's SHA256 fingerprint, for the screen a
	// person confirms on.
	Fingerprint string `json:"fingerprint,omitempty"`
	// Keys is how many keys keyscan found and the file now holds.
	Keys int `json:"keys"`
}

// TrustHost records a host's keys in the managed file. It runs ssh-keyscan
// against the host — a fetch that authenticates nothing, which is exactly why
// it needs a person reading the fingerprint before they call it — and appends
// what it found. A host already trusted returns its record unchanged: trust is
// not re-decided by accident.
func (b *Book) TrustHost(target string) (TrustResult, error) {
	keyscan, err := lookSSHTool("ssh-keyscan")
	if err != nil {
		return TrustResult{}, fmt.Errorf("%w (ssh-keyscan, like ssh, is part of the platform's OpenSSH)", ErrNoSSH)
	}
	keygen, err := lookSSHTool("ssh-keygen")
	if err != nil {
		return TrustResult{}, fmt.Errorf("%w (ssh-keygen, like ssh, is part of the platform's OpenSSH)", ErrNoSSH)
	}

	host := hostOf(target)
	if b.hostIsKnown(keygen, host) {
		result, err := b.fingerprint(keygen, host)
		if err != nil {
			return TrustResult{}, err
		}
		return result, nil
	}

	scan := exec.CommandContext(context.Background(), keyscan, "-t", "ed25519,ecdsa", "-T", "10", host)
	lines, err := outputTool(scan)
	if err != nil {
		return TrustResult{}, fmt.Errorf("%w: keyscan %s: %w", ErrNotTrusted, host, err)
	}
	keys := nonCommentLines(string(lines))
	if len(keys) == 0 {
		return TrustResult{}, fmt.Errorf("%w: keyscan %s found no host key", ErrNotTrusted, host)
	}

	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return TrustResult{}, fmt.Errorf("create the remote directory: %w", err)
	}
	file, err := os.OpenFile(b.KnownHostsPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return TrustResult{}, fmt.Errorf("%w: open %s: %w", ErrNotTrusted, b.KnownHostsPath(), err)
	}
	for _, key := range keys {
		if _, err := file.WriteString(key + "\n"); err != nil {
			_ = file.Close()
			return TrustResult{}, fmt.Errorf("%w: write %s: %w", ErrNotTrusted, b.KnownHostsPath(), err)
		}
	}
	if err := file.Close(); err != nil {
		return TrustResult{}, fmt.Errorf("%w: close %s: %w", ErrNotTrusted, b.KnownHostsPath(), err)
	}

	result, err := b.fingerprint(keygen, host)
	if err != nil {
		return TrustResult{}, err
	}
	if result.Keys < len(keys) {
		result.Keys = len(keys)
	}
	return result, nil
}

// TrustOptions is the ssh options that pin every connection to the managed
// file: verification is not optional, and the file is ours alone, so a
// system-level change cannot quietly answer for this machine.
func (b *Book) TrustOptions() []string {
	return []string{
		"-o", "UserKnownHostsFile=" + b.KnownHostsPath(),
		"-o", "StrictHostKeyChecking=yes",
	}
}

// Trusted reports whether the host has keys in the managed file, and the
// fingerprint a confirmation screen would show when it does.
func (b *Book) Trusted(target string) (TrustResult, bool, error) {
	keygen, err := lookSSHTool("ssh-keygen")
	if err != nil {
		return TrustResult{}, false, fmt.Errorf("%w (ssh-keygen is part of the platform's OpenSSH)", ErrNoSSH)
	}
	host := hostOf(target)
	if !b.hostIsKnown(keygen, host) {
		return TrustResult{}, false, nil
	}
	result, err := b.fingerprint(keygen, host)
	if err != nil {
		return TrustResult{}, false, err
	}
	return result, true, nil
}

// Retrust removes a host's keys from the managed file — the explicit path back
// after a change the person has decided to accept — and records the new ones.
func (b *Book) Retrust(target string) (TrustResult, error) {
	keygen, err := lookSSHTool("ssh-keygen")
	if err != nil {
		return TrustResult{}, fmt.Errorf("%w (ssh-keygen is part of the platform's OpenSSH)", ErrNoSSH)
	}
	host := hostOf(target)
	remove := exec.CommandContext(context.Background(), keygen, "-R", host, "-f", b.KnownHostsPath())
	if _, err := outputTool(remove); err != nil {
		return TrustResult{}, fmt.Errorf("retrust %s: clear the old key: %w", host, err)
	}
	return b.TrustHost(target)
}

// hostOf is the host part of an ssh destination: `user@host` names the host
// after the one `@`, and a bare alias is the whole thing.
func hostOf(target string) string {
	if at := strings.LastIndex(target, "@"); at >= 0 {
		return target[at+1:]
	}
	return target
}

func (b *Book) hostIsKnown(keygen, host string) bool {
	check := exec.CommandContext(context.Background(), keygen, "-F", host, "-f", b.KnownHostsPath())
	out, err := outputTool(check)
	return err == nil && len(nonCommentLines(string(out))) > 0
}

func (b *Book) fingerprint(keygen, host string) (TrustResult, error) {
	list := exec.CommandContext(context.Background(), keygen, "-lf", b.KnownHostsPath())
	out, err := outputTool(list)
	if err != nil {
		return TrustResult{}, fmt.Errorf("read the fingerprint of %s: %w", host, err)
	}
	lines := nonCommentLines(string(out))
	result := TrustResult{Host: host, Keys: len(lines)}
	for _, line := range lines {
		if fields := strings.Fields(line); len(fields) >= 2 {
			result.Fingerprint = fields[1]
			break
		}
	}
	return result, nil
}

// nonCommentLines keeps what a known_hosts tool actually recorded: keyscan
// pads its output with comment banners, and ssh-keygen -l lists one line per
// key.
func nonCommentLines(body string) []string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out
}
