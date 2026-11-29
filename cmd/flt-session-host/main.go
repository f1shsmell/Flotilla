// Command flt-session-host holds one session's agent handles — the ConPTY or
// the ACP stdio pair — so a daemon restart never costs a live session.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/f1shsmell/flotilla/internal/acp"
	"github.com/f1shsmell/flotilla/internal/home"
	"github.com/f1shsmell/flotilla/internal/host"
	"github.com/f1shsmell/flotilla/internal/ipc"
	"github.com/f1shsmell/flotilla/internal/session"
	"github.com/f1shsmell/flotilla/internal/version"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "flt-session-host:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("flt-session-host", flag.ContinueOnError)

	var (
		sessionID  = fs.String("session", "", "session id this host holds")
		mode       = fs.String("mode", string(session.ModePTY), "how to talk to the agent: pty or acp")
		command    = fs.String("command", "", "agent command to run")
		dir        = fs.String("dir", "", "working directory for the agent")
		policy     = fs.String("policy", acp.Supervised.String(), "ACP permission policy: supervised, accept-edits, auto or full-access")
		permWait   = fs.Duration("permission-wait", 0, "how long to wait for a permission answer before refusing it; zero waits forever")
		seqBase    = fs.Uint64("seq-base", 0, "host number the first update continues from; zero starts at 1")
		cols       = fs.Int("cols", 80, "initial PTY columns")
		rows       = fs.Int("rows", 24, "initial PTY rows")
		adapter    = fs.String("adapter", "", "JSON operational knowledge for the agent: blocked patterns, paste mode, resume arguments")
		channel    = fs.String("channel", version.Channel, "release channel this host serves")
		mcpCommand = fs.String("mcp", "", "flt executable to register as the agent's fleet tool server; empty registers none")
		parent     = fs.String("parent", "", "session that started this one, when an agent asked for it")
		resumeID   = fs.String("resume", "", "ACP conversation id this host reopens instead of starting a new one")
		showVer    = fs.Bool("version", false, "print the build version and exit")
		flagOutput = fs.Output()
	)

	fs.Usage = func() {
		_, _ = fmt.Fprintf(flagOutput, "usage: flt-session-host --session <id> --command <agent> [flags] -- [agent args]\n")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse arguments: %w", err)
	}

	if *showVer {
		// stdout, not the flag set's own output: a caller captures the version
		// through a pipe, and usage text on stderr must not get in the way.
		_, _ = fmt.Fprintln(out, version.String())
		return nil
	}
	if *sessionID == "" {
		fs.Usage()
		return errors.New("--session is required")
	}
	if *command == "" {
		fs.Usage()
		return errors.New("--command is required")
	}

	parsedPolicy, err := parsePolicy(*policy)
	if err != nil {
		return err
	}

	parsedAdapter, err := parseAdapter(*adapter)
	if err != nil {
		return err
	}

	paths, err := home.Resolve(*channel)
	if err != nil {
		return fmt.Errorf("resolve state paths: %w", err)
	}

	token, err := ipc.ReadTokenFile(paths.Token)
	if err != nil {
		return fmt.Errorf("read the connection token: %w", err)
	}

	logger, closeLog, err := newLogger(paths.Logs, "flt-session-host")
	if err != nil {
		return err
	}
	defer closeLog()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	h, err := host.Start(ctx, host.Config{
		ID:             session.ID(*sessionID),
		ResumeID:       session.ID(*resumeID),
		Mode:           session.Mode(*mode),
		Token:          token,
		StateDir:       paths.Sessions,
		Command:        *command,
		Args:           fs.Args(),
		Dir:            *dir,
		Channel:        *channel,
		MCPCommand:     *mcpCommand,
		Parent:         session.ID(*parent),
		Policy:         parsedPolicy,
		PermissionWait: *permWait,
		Adapter:        parsedAdapter,
		SeqBase:        *seqBase,
		Cols:           *cols,
		Rows:           *rows,
	}, session.NewRegistry(paths.Sessions), logger)
	if err != nil {
		return fmt.Errorf("start the session host: %w", err)
	}
	defer func() { _ = h.Close() }()

	if err := h.Serve(ctx); err != nil {
		return fmt.Errorf("serve session %q: %w", *sessionID, err)
	}
	return nil
}

// parsePolicy maps a flag value onto a policy.
func parsePolicy(name string) (acp.Policy, error) {
	for _, p := range []acp.Policy{acp.Supervised, acp.AcceptEdits, acp.Auto, acp.FullAccess} {
		if p.String() == name {
			return p, nil
		}
	}
	return 0, fmt.Errorf("unknown policy %q: use supervised, accept-edits, auto or full-access", name)
}

func newLogger(dir, name string) (*slog.Logger, func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create log directory %q: %w", dir, err)
	}

	f, err := os.OpenFile(filepath.Join(dir, name+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("open %s log: %w", name, err)
	}

	return slog.New(slog.NewTextHandler(f, nil)), func() { _ = f.Close() }, nil
}
