package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/f1shsmell/flotilla/internal/daemon"
	"github.com/f1shsmell/flotilla/internal/home"
	"github.com/f1shsmell/flotilla/internal/ipc"
	"github.com/f1shsmell/flotilla/internal/remote"
	"github.com/f1shsmell/flotilla/internal/session"
)

// remoteCommand is `flt remote`: the far tier as a terminal sees it. An add
// records a far daemon the local daemon will dial through an SSH forward; a
// list shows what is configured and what its link says; a trust decision is
// recorded before any dial happens.
func remoteCommand(args []string, channel string, asJSON bool, stdin io.Reader, out io.Writer) error {
	if len(args) == 0 {
		_, _ = io.WriteString(out, remoteUsage)
		return nil
	}
	switch args[0] {
	case "add":
		return remoteAdd(args[1:], channel, asJSON, stdin, out)
	case "list":
		return remoteList(args[1:], channel, asJSON, out)
	case "rm":
		return remoteRemove(args[1:], channel, asJSON, stdin, out)
	case "trust":
		return remoteTrust(args[1:], channel, asJSON, stdin, out)
	case "bootstrap":
		return remoteBootstrap(args[1:], channel, asJSON, out)
	default:
		return fmt.Errorf("unknown remote command %q", args[0])
	}
}

const remoteUsage = `usage: flt remote add [--target user@host] [--workspace dir] [--port N] [--token-file f] <name>
       flt remote bootstrap <name>
       flt remote list
       flt remote rm [--yes] <name>
       flt remote trust [--yes] <user@host>

A remote is one far daemon: the machine ssh reaches, the workspace it serves,
and the loopback port it listens on there. The local daemon dials it through
an SSH forward and answers for the link; sessions on it appear in
flt status as <name>/<session id>.

  add        record the remote; the host key is trusted first, with one question
  bootstrap  install, start and read back the far daemon for a recorded remote
  list       show the configured remotes and their links
  rm         take a remote out of the book
  trust      record a host key decision on its own, before any add
`

// remoteAdd records one far daemon. The trust decision comes first — the
// question is about the machine, not the definition — and a refusal leaves
// nothing behind: no trust, no book entry, no token.
func remoteAdd(args []string, channel string, asJSON bool, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("flt remote add", flag.ContinueOnError)
	fs.SetOutput(out)
	target := fs.String("target", "", "the ssh destination, user@host or an ssh alias")
	workspace := fs.String("workspace", "", "the directory the far daemon serves, as the far machine spells it")
	port := fs.Int("port", 0, "the loopback port the far daemon listens on; zero means not bootstrapped yet")
	tokenFile := fs.String("token-file", "", "the file holding the far daemon's token; optional while the remote has no port")
	yes := fs.Bool("yes", false, "record the host key without asking; the fingerprint is still printed")
	fs.Usage = func() { _, _ = io.WriteString(out, remoteUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parse arguments: %w", err)
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("remote add takes exactly one name, got %q: flags go before the name", fs.Args())
	}

	paths, err := home.Resolve(channel)
	if err != nil {
		return fmt.Errorf("resolve state paths: %w", err)
	}

	req := remote.AddRequest{Name: fs.Arg(0), Target: *target, Workspace: *workspace, Port: *port}
	if err := confirmTrust(paths, req.Target, *yes, asJSON, stdin, out); err != nil {
		return err
	}

	token, err := readRemoteToken(*tokenFile)
	if err != nil {
		return err
	}
	req.Token = token

	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	client, err := dialDaemon(ctx, channel, paths)
	if err != nil {
		return err
	}
	defer client.Close()

	status, err := client.AddRemote(ctx, req)
	if err != nil {
		return fmt.Errorf("record the remote: %w", err)
	}
	if asJSON {
		return printJSON(out, status, "encode the remote")
	}
	lines := []string{fmt.Sprintf("added %s → %s (%s)", status.Name, status.Target, status.Workspace)}
	if status.Addr != "" {
		lines = append(lines, fmt.Sprintf("  link %s, forward %s", status.State, status.Addr))
	} else {
		lines = append(lines, "  not bootstrapped yet: add --port and --token-file to start the forward")
	}
	return print(out, strings.Join(lines, "\n"))
}

// remoteBootstrap runs the far machine's setup through the daemon: the
// binaries go over, the daemon starts, its port and token come back, and the
// link goes live. The call takes minutes and says so up front.
func remoteBootstrap(args []string, channel string, asJSON bool, out io.Writer) error {
	fs := flag.NewFlagSet("flt remote bootstrap", flag.ContinueOnError)
	fs.SetOutput(out)
	binaries := fs.String("binaries", "", "the directory holding flt-daemon and flt-session-host; empty means beside the daemon")
	fs.Usage = func() { _, _ = io.WriteString(out, remoteUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parse arguments: %w", err)
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("remote bootstrap takes exactly one name, got %q: flags go before the name", fs.Args())
	}

	paths, err := home.Resolve(channel)
	if err != nil {
		return fmt.Errorf("resolve state paths: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), bootstrapCallTimeout)
	defer cancel()
	client, err := dialDaemon(ctx, channel, paths)
	if err != nil {
		return err
	}
	defer client.Close()

	if !asJSON {
		if err := print(out, fmt.Sprintf("bootstrapping %s: the binaries go over, the daemon starts, the port comes back. This takes a minute.", fs.Arg(0))); err != nil {
			return err
		}
	}
	status, err := client.BootstrapRemote(ctx, fs.Arg(0), *binaries)
	if err != nil {
		return fmt.Errorf("bootstrap the remote: %w", err)
	}
	if asJSON {
		return printJSON(out, status, "encode the remote")
	}
	return print(out, fmt.Sprintf("%s is %s; the forward serves %s", status.Name, status.State, status.Addr))
}

// bootstrapCallTimeout bounds the whole bootstrap: an install plus a start
// plus a read-back. A machine slower than this is a machine to look at.
const bootstrapCallTimeout = 5 * time.Minute

func remoteList(args []string, channel string, asJSON bool, out io.Writer) error {
	fs := flag.NewFlagSet("flt remote list", flag.ContinueOnError)
	fs.SetOutput(out)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parse arguments: %w", err)
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("remote list takes no arguments, got %q", fs.Args())
	}

	paths, err := home.Resolve(channel)
	if err != nil {
		return fmt.Errorf("resolve state paths: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	client, err := dialDaemon(ctx, channel, paths)
	if err != nil {
		return err
	}
	defer client.Close()

	remotes, err := client.Remotes(ctx)
	if err != nil {
		return fmt.Errorf("read the remotes: %w", err)
	}
	if asJSON {
		if remotes == nil {
			remotes = []remote.Status{}
		}
		return printJSON(out, remotes, "encode the remotes")
	}
	if len(remotes) == 0 {
		return print(out, "no remotes configured; a remote is one far daemon behind an ssh forward")
	}
	for _, r := range remotes {
		line := fmt.Sprintf("%s\t%s\t%s", r.Name, r.Target, r.Workspace)
		if r.State == remote.StateIdle {
			line += "\tidle (not bootstrapped)"
		} else {
			line += fmt.Sprintf("\t%s\t%s", r.State, r.Addr)
		}
		if err := print(out, line); err != nil {
			return err
		}
	}
	return nil
}

func remoteRemove(args []string, channel string, asJSON bool, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("flt remote rm", flag.ContinueOnError)
	fs.SetOutput(out)
	yes := fs.Bool("yes", false, "remove without asking")
	fs.Usage = func() { _, _ = io.WriteString(out, remoteUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parse arguments: %w", err)
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("remote rm takes exactly one name, got %q: flags go before the name", fs.Args())
	}

	paths, err := home.Resolve(channel)
	if err != nil {
		return fmt.Errorf("resolve state paths: %w", err)
	}
	if asJSON && !*yes {
		return errors.New("remote rm --json needs --yes: machine output cannot answer a prompt")
	}
	if !asJSON && !*yes {
		if err := print(out, fmt.Sprintf("remove remote %s: its forward stops and its token file goes", fs.Arg(0))); err != nil {
			return err
		}
		agreed, err := ask(stdin, out)
		if err != nil {
			return err
		}
		if !agreed {
			return errNoConsent
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	client, err := dialDaemon(ctx, channel, paths)
	if err != nil {
		return err
	}
	defer client.Close()
	if err := client.RemoveRemote(ctx, fs.Arg(0)); err != nil {
		return fmt.Errorf("remove the remote: %w", err)
	}
	if asJSON {
		return printJSON(out, map[string]string{"name": fs.Arg(0), "removed": "true"}, "encode the removal")
	}
	return print(out, "removed "+fs.Arg(0))
}

// remoteTrust records the host key decision on its own: the flow a person
// follows before anything dials, or the way back after a key change they have
// decided to accept.
func remoteTrust(args []string, channel string, asJSON bool, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("flt remote trust", flag.ContinueOnError)
	fs.SetOutput(out)
	yes := fs.Bool("yes", false, "trust without asking; the fingerprint is still printed")
	fs.Usage = func() { _, _ = io.WriteString(out, remoteUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parse arguments: %w", err)
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("remote trust takes exactly one target, got %q", fs.Args())
	}

	paths, err := home.Resolve(channel)
	if err != nil {
		return fmt.Errorf("resolve state paths: %w", err)
	}
	return confirmTrust(paths, fs.Arg(0), *yes, asJSON, stdin, out)
}

// confirmTrust is the one question the far tier asks: this machine's key, as
// keyscan sees it right now, recorded in the managed file for every later
// connection to check against. A no leaves the file as it was.
func confirmTrust(paths home.Paths, target string, yes, asJSON bool, stdin io.Reader, out io.Writer) error {
	if strings.TrimSpace(target) == "" {
		return errors.New("no ssh target: a remote names the machine it dials")
	}

	book := remote.NewBook(paths.Remote)
	result, trusted, err := book.Trusted(target)
	if err != nil {
		return fmt.Errorf("read the trust record: %w", err)
	}
	if trusted {
		if asJSON {
			return printJSON(out, result, "encode the trust record")
		}
		return print(out, fmt.Sprintf("%s is already trusted: %s", target, result.Fingerprint))
	}

	first, err := book.TrustHost(target)
	if err != nil {
		return fmt.Errorf("record the host key: %w", err)
	}
	if !asJSON {
		if err := print(out, fmt.Sprintf("host key for %s:", target)); err != nil {
			return err
		}
		if err := print(out, "  "+first.Fingerprint); err != nil {
			return err
		}
	}
	if !yes {
		agreed, err := askTrust(stdin, out)
		if err != nil {
			return err
		}
		if !agreed {
			// Take the record back out: a trust decision the person did not
			// make must not survive the refusal.
			if _, err := book.Retrust(target); err != nil {
				return fmt.Errorf("undo the trust record: %w", err)
			}
			return errNoConsent
		}
	}
	if asJSON {
		return printJSON(out, first, "encode the trust record")
	}
	return print(out, fmt.Sprintf("trusted %s; every later connection is checked against this key", target))
}

// askTrust puts the one question a host key deserves. The default is no: a
// closed stdin or a stray enter must not pin a machine nobody looked at.
func askTrust(stdin io.Reader, out io.Writer) (bool, error) {
	if stdin == nil {
		return false, nil
	}
	if _, err := fmt.Fprint(out, "trust this host key? [y/N] "); err != nil {
		return false, fmt.Errorf("ask the question: %w", err)
	}
	reader := bufio.NewReader(stdin)
	answer, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read the answer: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}

func readRemoteToken(tokenFile string) (string, error) {
	if tokenFile == "" {
		return "", nil
	}
	payload, err := os.ReadFile(tokenFile)
	if err != nil {
		return "", fmt.Errorf("read the token file: %w", err)
	}
	token := strings.TrimSpace(string(payload))
	if token == "" {
		return "", fmt.Errorf("%s holds no token", tokenFile)
	}
	return token, nil
}

func dialDaemon(ctx context.Context, channel string, paths home.Paths) (*daemon.Client, error) {
	token, err := ipc.ReadTokenFile(paths.Token)
	if err != nil {
		return nil, fmt.Errorf("read the connection token: %w", err)
	}
	client, err := daemon.Connect(ctx, channel, token, paths.Sessions)
	if err != nil {
		return nil, fmt.Errorf("the %s daemon is not running: %w", channel, err)
	}
	return client, nil
}

// remoteFleet is what `flt status` appends for one far daemon: the sessions
// it serves, spelled with the machine scope a mixed fleet needs.
type remoteFleet struct {
	name     string
	sessions []daemon.StatusEntry
	err      error
}

// fetchRemoteFleets asks every live remote for its own status, through its
// forward, with the token on file. A remote that does not answer is part of
// the answer — a fleet that hides a dead machine lies about the world.
func fetchRemoteFleets(ctx context.Context, paths home.Paths, remotes []remote.Status) []remoteFleet {
	out := make([]remoteFleet, 0, len(remotes))
	for _, r := range remotes {
		fleet := remoteFleet{name: r.Name}
		if r.Addr == "" {
			fleet.err = errors.New("not bootstrapped")
			out = append(out, fleet)
			continue
		}
		token, err := ipc.ReadTokenFile(filepath.Join(paths.Remote, r.Name+".token"))
		if err != nil {
			fleet.err = fmt.Errorf("no token on file: %w", err)
			out = append(out, fleet)
			continue
		}
		dialCtx, cancel := context.WithTimeout(ctx, callTimeout)
		conn, err := ipc.Dial(dialCtx, ipc.Address{Channel: r.Name, Kind: ipc.TCP, Addr: r.Addr}, "", ipc.Config{
			Token:  token,
			Role:   "cli",
			Client: "flt",
		})
		if err != nil {
			cancel()
			fleet.err = fmt.Errorf("dial the forward: %w", err)
			out = append(out, fleet)
			continue
		}
		raw, err := conn.Call(dialCtx, session.MethodDaemonStatus, struct{}{})
		cancel()
		if err != nil {
			conn.Close()
			fleet.err = fmt.Errorf("ask for the fleet: %w", err)
			out = append(out, fleet)
			continue
		}
		conn.Close()
		var st daemon.Status
		if err := json.Unmarshal(raw, &st); err != nil {
			fleet.err = fmt.Errorf("decode the fleet: %w", err)
			out = append(out, fleet)
			continue
		}
		fleet.sessions = st.Sessions
		out = append(out, fleet)
	}
	return out
}
