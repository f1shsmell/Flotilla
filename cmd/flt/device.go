package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/f1shsmell/flotilla/internal/home"
	"github.com/f1shsmell/flotilla/internal/remote"
)

// deviceCommand is `flt device`: the pairing table as a terminal drives it. A
// pair prints the link and the grouped code — the two things a person and a
// phone camera both read; a remove kills one code on every lane at once.
func deviceCommand(args []string, channel string, asJSON bool, stdin io.Reader, out io.Writer) error {
	if len(args) == 0 {
		_, _ = io.WriteString(out, deviceUsage)
		return nil
	}
	switch args[0] {
	case "pair":
		return devicePair(args[1:], channel, asJSON, stdin, out)
	case "list":
		return deviceList(args[1:], channel, asJSON, out)
	case "rm":
		return deviceRemove(args[1:], channel, asJSON, stdin, out)
	case "reset":
		return deviceReset(args[1:], channel, asJSON, stdin, out)
	default:
		return fmt.Errorf("unknown device command %q", args[0])
	}
}

const deviceUsage = `usage: flt device pair [--yes] <name>
       flt device list
       flt device rm [--yes] <id>
       flt device reset [--yes]

A pairing issues one 256-bit code for one device. The code is the whole
credential: every lane that checks a code checks this table, so removing an
entry kills the code everywhere at once, and a device added back pairs with a
fresh code.

  pair    issue a code; print the link and the grouped code
  list    show the devices, their ids and when each was last seen
  rm      remove one device's code
  reset   clear the table; every paired device's code dies
`

func devicePair(args []string, channel string, asJSON bool, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("flt device pair", flag.ContinueOnError)
	fs.SetOutput(out)
	yes := fs.Bool("yes", false, "issue the code without asking")
	fs.Usage = func() { _, _ = io.WriteString(out, deviceUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parse arguments: %w", err)
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("device pair takes exactly one name, got %q: flags go before the name", fs.Args())
	}

	paths, err := home.Resolve(defaultChannel())
	if err != nil {
		return fmt.Errorf("resolve state paths: %w", err)
	}
	if asJSON && !*yes {
		return errors.New("device pair --json needs --yes: machine output cannot answer a prompt")
	}

	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	client, err := dialDaemon(ctx, channel, paths)
	if err != nil {
		return err
	}
	defer client.Close()

	if !asJSON {
		if err := print(out, fmt.Sprintf("issue a pairing code for %s?", fs.Arg(0))); err != nil {
			return err
		}
		if !*yes {
			agreed, err := ask(stdin, out)
			if err != nil {
				return err
			}
			if !agreed {
				return errNoConsent
			}
		}
	}
	pairing, err := client.PairDevice(ctx, fs.Arg(0))
	if err != nil {
		return fmt.Errorf("pair the device: %w", err)
	}
	if asJSON {
		return printJSON(out, pairing, "encode the pairing")
	}
	return print(out, strings.Join([]string{
		fmt.Sprintf("paired %s (%s)", pairing.Device.Name, pairing.Device.ID),
		"  scan or paste on the device:",
		"  " + pairing.URI,
		"  or compare it by eye:",
		"  " + pairing.Grouped,
		"  the code is the credential: it works until this device is removed",
	}, "\n"))
}

func deviceList(args []string, channel string, asJSON bool, out io.Writer) error {
	fs := flag.NewFlagSet("flt device list", flag.ContinueOnError)
	fs.SetOutput(out)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parse arguments: %w", err)
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("device list takes no arguments, got %q", fs.Args())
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

	devices, err := client.Devices(ctx)
	if err != nil {
		return fmt.Errorf("read the devices: %w", err)
	}
	if asJSON {
		if devices == nil {
			devices = []remote.Device{}
		}
		return printJSON(out, devices, "encode the devices")
	}
	if len(devices) == 0 {
		return print(out, "no devices paired; a pairing issues one code one device reads")
	}
	for _, device := range devices {
		last := device.LastSeen
		if last == "" {
			last = "never connected"
		}
		if err := print(out, fmt.Sprintf("%s\t%s\t%s", device.ID, device.Name, last)); err != nil {
			return err
		}
	}
	return nil
}

func deviceRemove(args []string, channel string, asJSON bool, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("flt device rm", flag.ContinueOnError)
	fs.SetOutput(out)
	yes := fs.Bool("yes", false, "remove without asking")
	fs.Usage = func() { _, _ = io.WriteString(out, deviceUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parse arguments: %w", err)
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("device rm takes exactly one id, got %q: flags go before the id", fs.Args())
	}

	paths, err := home.Resolve(channel)
	if err != nil {
		return fmt.Errorf("resolve state paths: %w", err)
	}
	if asJSON && !*yes {
		return errors.New("device rm --json needs --yes: machine output cannot answer a prompt")
	}
	if !asJSON && !*yes {
		if err := print(out, fmt.Sprintf("remove device %s? its code dies on every lane", fs.Arg(0))); err != nil {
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
	if err := client.RemoveDevice(ctx, fs.Arg(0)); err != nil {
		return fmt.Errorf("remove the device: %w", err)
	}
	if asJSON {
		return printJSON(out, map[string]string{"id": fs.Arg(0), "removed": "true"}, "encode the removal")
	}
	return print(out, "removed "+fs.Arg(0))
}

func deviceReset(args []string, channel string, asJSON bool, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("flt device reset", flag.ContinueOnError)
	fs.SetOutput(out)
	yes := fs.Bool("yes", false, "reset without asking")
	fs.Usage = func() { _, _ = io.WriteString(out, deviceUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parse arguments: %w", err)
	}

	paths, err := home.Resolve(channel)
	if err != nil {
		return fmt.Errorf("resolve state paths: %w", err)
	}
	if asJSON && !*yes {
		return errors.New("device reset --json needs --yes: machine output cannot answer a prompt")
	}
	if !asJSON && !*yes {
		if err := print(out, "reset pairing? every paired device's code dies"); err != nil {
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
	if err := client.ResetDevices(ctx); err != nil {
		return fmt.Errorf("reset the devices: %w", err)
	}
	if asJSON {
		return printJSON(out, map[string]string{"reset": "true"}, "encode the reset")
	}
	return print(out, "pairing reset")
}
