package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/f1shsmell/flotilla/internal/agent"
	"github.com/f1shsmell/flotilla/internal/home"
)

// packCommand is `flt pack`: install, list and remove the agent packs a
// community ships as data. An install writes adapter files, which the daemon
// reads on its next start; it fetches nothing and runs nothing.
func packCommand(args []string, asJSON bool, stdin io.Reader, out io.Writer) error {
	if len(args) == 0 {
		_, _ = io.WriteString(out, packUsage)
		return nil
	}
	switch args[0] {
	case "install":
		return packInstall(args[1:], asJSON, stdin, out)
	case "list":
		return packList(args[1:], asJSON, out)
	case "rm":
		return packRemove(args[1:], asJSON, stdin, out)
	default:
		return fmt.Errorf("unknown pack command %q", args[0])
	}
}

const packUsage = `usage: flt pack install [--yes] [--force] <pack.zip>
       flt pack list
       flt pack rm [--yes] <name>

A pack is one zip: a manifest.json and the adapter files it declares. An
install copies those adapter files into config/adapters and files a receipt
under config/packs; a remove takes out exactly what the receipt lists. Flags
go before the argument.

  install  decode the pack, print what it would write, ask, then write
  list     print the installed packs and the agents each brought
  rm       remove a pack's adapter files and its receipt
`

// packInstall mirrors `flt install`'s discipline: the plan is printed, one
// question stands between the plan and the write, and --json needs --yes
// because machine output has nowhere to ask.
func packInstall(args []string, asJSON bool, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("flt pack install", flag.ContinueOnError)
	fs.SetOutput(out)
	yes := fs.Bool("yes", false, "install without asking; the plan is still printed")
	force := fs.Bool("force", false, "replace adapter files that already exist")
	fs.Usage = func() { _, _ = io.WriteString(out, packUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parse arguments: %w", err)
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("pack install takes exactly one zip path, got %q: flags go before the path", fs.Args())
	}

	paths, err := home.Resolve(defaultChannel())
	if err != nil {
		return fmt.Errorf("resolve state paths: %w", err)
	}

	manifest, _, err := agent.ReadPack(fs.Arg(0))
	if err != nil {
		return fmt.Errorf("read the pack: %w", err)
	}
	if asJSON && !*yes {
		return errors.New("pack install --json needs --yes: machine output cannot answer a prompt")
	}

	names := make([]string, 0, len(manifest.Agents))
	for _, file := range manifest.Agents {
		names = append(names, adapterTarget(paths.Config, file))
	}
	if !asJSON {
		lines := []string{
			fmt.Sprintf("install pack %s %s (%d agents)", manifest.Name, manifest.Version, len(manifest.Agents)),
			fmt.Sprintf("  from %s", fs.Arg(0)),
		}
		for _, name := range names {
			lines = append(lines, "  writes "+name)
		}
		if err := print(out, strings.Join(lines, "\n")); err != nil {
			return err
		}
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

	record, err := agent.InstallPack(paths.Config, fs.Arg(0), *force)
	if err != nil {
		return fmt.Errorf("install the pack: %w", err)
	}
	if asJSON {
		return printJSON(out, record, "encode the pack record")
	}
	lines := []string{fmt.Sprintf("installed pack %s %s", record.Manifest.Name, record.Manifest.Version)}
	for _, file := range record.Files {
		lines = append(lines, fmt.Sprintf("  adapter %s", adapterTarget(paths.Config, file)))
	}
	lines = append(lines, "  the daemon reads them on its next start: restart it, or relaunch the app")
	return print(out, strings.Join(lines, "\n"))
}

// packList prints the installed packs. The agents each brought are the file
// names, which is what the receipt holds; what an agent does is the catalog's
// answer, not the pack's.
func packList(args []string, asJSON bool, out io.Writer) error {
	fs := flag.NewFlagSet("flt pack list", flag.ContinueOnError)
	fs.SetOutput(out)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parse arguments: %w", err)
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("pack list takes no arguments, got %q", fs.Args())
	}

	paths, err := home.Resolve(defaultChannel())
	if err != nil {
		return fmt.Errorf("resolve state paths: %w", err)
	}
	records, problems := agent.ListPacks(paths.Config)

	if asJSON {
		report := struct {
			Packs    []agent.PackRecord `json:"packs"`
			Problems []string           `json:"problems,omitempty"`
		}{records, problems}
		if report.Packs == nil {
			report.Packs = []agent.PackRecord{}
		}
		return printJSON(out, report, "encode the pack list")
	}
	for _, problem := range problems {
		if err := print(out, "! "+problem); err != nil {
			return err
		}
	}
	if len(records) == 0 {
		return print(out, "no packs installed; a pack is one zip of agent adapters (see PACKS.md)")
	}
	for _, record := range records {
		if err := print(out, fmt.Sprintf("%s %s — %d agents",
			record.Manifest.Name, record.Manifest.Version, len(record.Files))); err != nil {
			return err
		}
		for _, file := range record.Files {
			if err := print(out, "  "+file); err != nil {
				return err
			}
		}
	}
	return nil
}

// packRemove takes a pack out. The default is the safe one: a removal deletes
// files, so it needs the same explicit consent an install gets.
func packRemove(args []string, asJSON bool, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("flt pack rm", flag.ContinueOnError)
	fs.SetOutput(out)
	yes := fs.Bool("yes", false, "remove without asking")
	fs.Usage = func() { _, _ = io.WriteString(out, packUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("parse arguments: %w", err)
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("pack rm takes exactly one pack name, got %q: flags go before the name", fs.Args())
	}

	paths, err := home.Resolve(defaultChannel())
	if err != nil {
		return fmt.Errorf("resolve state paths: %w", err)
	}
	name := fs.Arg(0)
	record, err := readRecordFor(paths.Config, name)
	if err != nil {
		return err
	}
	if asJSON && !*yes {
		return errors.New("pack rm --json needs --yes: machine output cannot answer a prompt")
	}
	if !asJSON {
		lines := []string{fmt.Sprintf("remove pack %s %s", record.Manifest.Name, record.Manifest.Version)}
		for _, file := range record.Files {
			lines = append(lines, "  removes "+adapterTarget(paths.Config, file))
		}
		if err := print(out, strings.Join(lines, "\n")); err != nil {
			return err
		}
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

	removed, err := agent.RemovePack(paths.Config, name)
	if err != nil {
		return fmt.Errorf("remove the pack: %w", err)
	}
	if asJSON {
		return printJSON(out, map[string]any{"name": name, "removed": removed}, "encode the removal")
	}
	return print(out, fmt.Sprintf("removed %s: %d adapter files", name, len(removed)))
}

// readRecordFor reads one pack's receipt for the preview a remove prints. A
// name the receipt directory does not hold is the error the user needs: the
// list that would have shown the right name is one command away.
func readRecordFor(configDir, name string) (agent.PackRecord, error) {
	records, problems := agent.ListPacks(configDir)
	for _, record := range records {
		if record.Manifest.Name == name {
			return record, nil
		}
	}
	err := fmt.Errorf("%s: %w", name, agent.ErrNoPack)
	if len(problems) > 0 {
		return agent.PackRecord{}, fmt.Errorf("%w (some pack records could not be read: %s)", err, strings.Join(problems, "; "))
	}
	return agent.PackRecord{}, err
}

func adapterTarget(configDir, file string) string {
	return filepath.Join(configDir, "adapters", file)
}
