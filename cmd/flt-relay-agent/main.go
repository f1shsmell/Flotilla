// Command flt-relay-agent is the desktop side of the far lane: it reads the
// paired devices' codes, registers each with the relay over an outbound
// websocket, answers phones' E2E handshakes, and bridges their tunnels to the
// local daemon as Role "phone" connections. The relay sees ciphertext; the
// daemon sees gated clients; the codes never leave the two ends.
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
	"strings"
	"syscall"
	"time"

	"github.com/gorilla/websocket"

	"github.com/f1shsmell/flotilla/internal/home"
	"github.com/f1shsmell/flotilla/internal/ipc"
	"github.com/f1shsmell/flotilla/internal/relayagent"
	"github.com/f1shsmell/flotilla/internal/remote"
	"github.com/f1shsmell/flotilla/internal/version"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "flt-relay-agent:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("flt-relay-agent", flag.ContinueOnError)

	var (
		relay    = fs.String("relay", "", "the relay to register with, wss://host[:port][/path]")
		relayOut = fs.Output()
		insecure = fs.Bool("insecure", false, "dial the relay over plain ws; for a test relay on loopback only")
		showVer  = fs.Bool("version", false, "print the build version and exit")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(relayOut, "usage: flt-relay-agent --relay wss://host <flags>\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse arguments: %w", err)
	}
	if *showVer {
		_, _ = fmt.Fprintln(out, version.String())
		return nil
	}
	if strings.TrimSpace(*relay) == "" {
		fs.Usage()
		return errors.New("no relay named: the agent has nowhere to register")
	}

	paths, err := home.Resolve(version.Channel)
	if err != nil {
		return fmt.Errorf("resolve state paths: %w", err)
	}

	book := remote.NewDeviceBook(paths.Remote)
	devices := book.List()
	if len(devices) == 0 {
		return errors.New("no devices paired; a pairing issues the code this agent serves")
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	credentials := make([]relayagent.DeviceCredential, 0, len(devices))
	for _, device := range devices {
		credentials = append(credentials, relayagent.DeviceCredential{Name: device.Name, Code: device.Code})
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	agent := relayagent.NewAgent(credentials,
		relayDialer(*relay, *insecure),
		daemonConnector(paths),
		logger)
	// A confirmed handshake is the last-seen fact the manager page shows.
	agent.OnDevice(func(name string) {
		book := remote.NewDeviceBook(paths.Remote)
		for _, device := range book.List() {
			if device.Name == name {
				_ = book.Touch(device.ID)
				return
			}
		}
	})

	logger.Info("relay agent starting", "devices", len(credentials), "relay", *relay)
	agent.Run(ctx)
	logger.Info("relay agent stopped")
	return nil
}

// relayDialer is the real websocket dial. A plain ws dial exists for a test
// relay on loopback, and the flag that allows it says so: a production relay
// is wss or nothing, because the tunnel's confidentiality is the E2E plus the
// transport's own.
func relayDialer(server string, insecure bool) relayagent.Dialer {
	return func(ctx context.Context, tokenHash string) (*websocket.Conn, error) {
		scheme := "wss"
		if insecure {
			scheme = "ws"
		}
		u := scheme + "://" + server + "/agent?th=" + tokenHash
		dialer := websocket.Dialer{}
		conn, _, err := dialer.DialContext(ctx, u, nil)
		if err != nil {
			return nil, fmt.Errorf("dial the relay: %w", err)
		}
		return conn, nil
	}
}

// daemonConnector opens the per-phone daemon connection: the local endpoint
// the tunnels bridge to, dialed as the phone role so the daemon's method
// table answers before any session surface does.
func daemonConnector(paths home.Paths) relayagent.DaemonConnector {
	return func(ctx context.Context) (relayagent.DaemonConn, error) {
		token, err := ipc.ReadTokenFile(paths.Token)
		if err != nil {
			return nil, fmt.Errorf("read the connection token: %w", err)
		}
		dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		addr := ipc.Address{Channel: version.Channel, Name: "daemon"}
		return relayagent.NewDaemonBridge(dialCtx, addr, paths.Sessions, token, "phone", "relay-agent")
	}
}
