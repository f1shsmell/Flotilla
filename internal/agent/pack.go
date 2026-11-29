package agent

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// The pack format is the community's way to ship agents as data: one zip that
// carries a manifest and the adapter files the manifest declares. Nothing in a
// pack is code — every file is decoded by the same strict reader as a user's
// adapter — so a pack can add agents but cannot change how any of them runs.

// ErrBadPack reports a zip that is not a pack this build will read: a broken
// manifest, an undeclared file, a name that would escape the adapter directory.
var ErrBadPack = errors.New("pack: not a readable pack")

// ErrPackExists reports an install that would overwrite a file already on disk.
var ErrPackExists = errors.New("pack: already installed")

// ErrNoPack reports a pack name the record directory does not hold.
var ErrNoPack = errors.New("pack: no such pack")

// Bounds on one pack. They exist because a pack is untrusted input: a manifest
// naming a thousand agents, or one adapter padded to a gigabyte, must fail at
// the read instead of the write.
const (
	maxPackEntries    = 64
	maxPackFileBytes  = 8 << 10
	maxPackTotalBytes = 256 << 10
	maxNameLen        = 64
	maxVersionLen     = 32
)

// PackManifest is the pack's manifest.json, decoded strictly: a field this
// build does not know is an error, because a typo would silently drop what the
// pack meant to say.
type PackManifest struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description,omitempty"`
	Agents      []string `json:"agents"`
}

// PackRecord is what an install leaves behind under config/packs, keyed by the
// pack's file name: the manifest as installed, the adapter files it wrote, and
// when. It is the receipt a remove reads, so removal takes out exactly what the
// install put in and nothing the user added since.
type PackRecord struct {
	Manifest    PackManifest `json:"manifest"`
	Files       []string     `json:"files"`
	InstalledAt string       `json:"installed_at"`
}

// PacksDir is the directory under the config root that holds pack records.
func PacksDir(configDir string) string {
	return filepath.Join(configDir, "packs")
}

// ReadPack reads a pack zip strictly. It returns the manifest and the payload
// of every file the manifest declares, keyed by file name. A zip whose entries
// escape the pack — an absolute path, a drive letter, a `..` segment, a
// backslash, a trailing dot or space Windows would rewrite, a second stream —
// is refused whole: the boundary is checked before any byte is decoded.
func ReadPack(zipPath string) (PackManifest, map[string][]byte, error) {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return PackManifest{}, nil, fmt.Errorf("%w: %w", ErrBadPack, err)
	}
	defer func() { _ = reader.Close() }()

	if len(reader.File) > maxPackEntries+1 {
		return PackManifest{}, nil, fmt.Errorf("%d entries exceeds %d: %w", len(reader.File), maxPackEntries+1, ErrBadPack)
	}

	var (
		total   int
		payload = make(map[string][]byte, len(reader.File))
	)
	for _, entry := range reader.File {
		if err := checkEntryName(entry.Name); err != nil {
			return PackManifest{}, nil, err
		}
		if entry.FileInfo().IsDir() {
			return PackManifest{}, nil, fmt.Errorf("%q is a directory: a pack is a flat list of files: %w", entry.Name, ErrBadPack)
		}
		if entry.Mode().IsRegular() && entry.Mode()&0o111 != 0 {
			return PackManifest{}, nil, fmt.Errorf("%q is executable: a pack carries data, nothing that runs: %w", entry.Name, ErrBadPack)
		}
		if entry.UncompressedSize64 > maxPackFileBytes {
			return PackManifest{}, nil, fmt.Errorf("%q is %d bytes, more than %d: %w", entry.Name, entry.UncompressedSize64, maxPackFileBytes, ErrBadPack)
		}
		total += int(entry.UncompressedSize64)
		if total > maxPackTotalBytes {
			return PackManifest{}, nil, fmt.Errorf("the pack totals %d bytes, more than %d: %w", total, maxPackTotalBytes, ErrBadPack)
		}

		file, err := entry.Open()
		if err != nil {
			return PackManifest{}, nil, fmt.Errorf("%w: open %q: %w", ErrBadPack, entry.Name, err)
		}
		body, err := io.ReadAll(io.LimitReader(file, maxPackFileBytes+1))
		_ = file.Close()
		if err != nil {
			return PackManifest{}, nil, fmt.Errorf("%w: read %q: %w", ErrBadPack, entry.Name, err)
		}
		if len(body) > maxPackFileBytes {
			return PackManifest{}, nil, fmt.Errorf("%q is more than %d bytes: %w", entry.Name, maxPackFileBytes, ErrBadPack)
		}
		if _, dup := payload[entry.Name]; dup {
			return PackManifest{}, nil, fmt.Errorf("%q appears twice in the zip: %w", entry.Name, ErrBadPack)
		}
		payload[entry.Name] = body
	}

	manifestBody, ok := payload[manifestName]
	if !ok {
		return PackManifest{}, nil, fmt.Errorf("no %s: %w", manifestName, ErrBadPack)
	}
	var manifest PackManifest
	dec := json.NewDecoder(bytes.NewReader(manifestBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&manifest); err != nil {
		return PackManifest{}, nil, fmt.Errorf("decode %s: %w: %w", manifestName, err, ErrBadPack)
	}
	if err := manifest.validate(); err != nil {
		return PackManifest{}, nil, err
	}

	agents := make(map[string][]byte, len(manifest.Agents))
	for _, name := range manifest.Agents {
		body, ok := payload[name]
		if !ok {
			return PackManifest{}, nil, fmt.Errorf("the manifest names %q, which the zip does not carry: %w", name, ErrBadPack)
		}
		agents[name] = body
	}
	// A file the manifest does not declare is refused, not ignored: it is either
	// a mistake or a smuggle, and neither should land in the adapter directory.
	for name := range payload {
		if name != manifestName && !declared(manifest.Agents, name) {
			return PackManifest{}, nil, fmt.Errorf("%q is in the zip but the manifest does not declare it: %w", name, ErrBadPack)
		}
	}
	return manifest, agents, nil
}

const manifestName = "manifest.json"

// checkEntryName refuses every path shape that would not land inside the
// adapter directory as a plain file name.
func checkEntryName(name string) error {
	if name == "" || !utf8.ValidString(name) {
		return fmt.Errorf("entry name is empty or not UTF-8: %w", ErrBadPack)
	}
	if strings.ContainsAny(name, `\/:`) {
		return fmt.Errorf("%q contains '\\', '/' or ':': %w", name, ErrBadPack)
	}
	if path.Clean(name) != name || path.IsAbs(name) {
		return fmt.Errorf("%q is not a plain file name: %w", name, ErrBadPack)
	}
	cleaned := strings.TrimSuffix(name, ".json")
	if strings.TrimRight(cleaned, ". ") != cleaned || strings.TrimSpace(name) != name {
		return fmt.Errorf("%q would be rewritten by the filesystem: %w", name, ErrBadPack)
	}
	return nil
}

// validate refuses a manifest that could not be installed or removed honestly.
func (m PackManifest) validate() error {
	if !validPackName(m.Name) {
		return fmt.Errorf("pack name %q: %w", m.Name, ErrBadPack)
	}
	if m.Version == "" || len(m.Version) > maxVersionLen || strings.TrimSpace(m.Version) != m.Version {
		return fmt.Errorf("pack version %q: %w", m.Version, ErrBadPack)
	}
	if len(m.Agents) == 0 || len(m.Agents) > maxPackEntries {
		return fmt.Errorf("the manifest declares %d agents, want 1 to %d: %w", len(m.Agents), maxPackEntries, ErrBadPack)
	}
	seen := make(map[string]bool, len(m.Agents))
	for _, name := range m.Agents {
		if err := checkEntryName(name); err != nil {
			return fmt.Errorf("agent file %q: %w", name, err)
		}
		if !strings.EqualFold(filepath.Ext(name), ".json") {
			return fmt.Errorf("agent file %q is not a .json adapter: %w", name, ErrBadPack)
		}
		if seen[name] {
			return fmt.Errorf("agent file %q is declared twice: %w", name, ErrBadPack)
		}
		seen[name] = true
	}
	return nil
}

// validPackName accepts the name a pack record may be filed under: a plain,
// lower-case file name segment the filesystem will not rewrite.
func validPackName(name string) bool {
	if name == "" || len(name) > maxNameLen || strings.TrimSpace(name) != name {
		return false
	}
	if strings.TrimRight(name, ". ") != name || strings.HasPrefix(name, ".") {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

func declared(names []string, name string) bool {
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

// InstallPack writes a pack's agents into the adapter directory and leaves the
// receipt a remove reads. Every target file that already exists is refused
// before anything is written — an install must not be the thing that discovers
// a user's hand-written adapter by destroying it — and a failure part-way
// removes the files it did write, so a failed install leaves no half pack.
func InstallPack(configDir, zipPath string, force bool) (PackRecord, error) {
	manifest, agents, err := ReadPack(zipPath)
	if err != nil {
		return PackRecord{}, err
	}

	// Every agent file is decoded and normalized before anything is written:
	// the write is the last step, and a pack half-landed is worse than one
	// refused.
	for _, name := range manifest.Agents {
		preset, err := decodeAdapter(agents[name])
		if err != nil {
			return PackRecord{}, fmt.Errorf("decode agent %q: %w: %w", name, err, ErrBadPack)
		}
		if strings.TrimSpace(preset.ID) == "" {
			preset.ID = strings.TrimSuffix(name, filepath.Ext(name))
		}
		if err := normalize(&preset); err != nil {
			return PackRecord{}, fmt.Errorf("agent %q: %w: %w", name, err, ErrBadPack)
		}
	}

	adapterDir := filepath.Join(configDir, "adapters")
	record := PackRecord{Manifest: manifest, Files: append([]string(nil), manifest.Agents...)}
	for _, file := range manifest.Agents {
		target := filepath.Join(adapterDir, file)
		if _, err := os.Stat(target); err == nil && !force {
			return PackRecord{}, fmt.Errorf("%s already exists: pass --force to replace it: %w", target, ErrPackExists)
		}
	}

	if err := os.MkdirAll(adapterDir, 0o700); err != nil {
		return PackRecord{}, fmt.Errorf("create the adapter directory: %w", err)
	}
	var written []string
	defer func() {
		for _, file := range written {
			_ = os.Remove(filepath.Join(adapterDir, file))
		}
	}()
	for _, file := range manifest.Agents {
		target := filepath.Join(adapterDir, file)
		if err := os.WriteFile(target, agents[file], 0o600); err != nil {
			return PackRecord{}, fmt.Errorf("write %s: %w", target, err)
		}
		written = append(written, file)
	}
	written = nil

	record.InstalledAt = time.Now().UTC().Format(time.RFC3339)
	if err := writePackRecord(configDir, record); err != nil {
		return PackRecord{}, err
	}
	return record, nil
}

// writePackRecord files the receipt under config/packs/<name>.json, after the
// adapter files are on disk: the record is the proof of completion, so a crash
// before it leaves adapters the catalog reads as user files and no receipt
// claiming otherwise.
func writePackRecord(configDir string, record PackRecord) error {
	dir := PacksDir(configDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create the pack directory: %w", err)
	}
	payload, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the pack record: %w", err)
	}
	target := filepath.Join(dir, record.Manifest.Name+".json")
	if err := os.WriteFile(target, payload, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", target, err)
	}
	return nil
}

// RemovePack takes a pack back out: exactly the files its receipt lists, then
// the receipt. A file that is already gone is noted and the removal carries on
// — the user may have deleted one by hand, and a receipt naming a missing file
// should not make the rest of the pack undeletable.
func RemovePack(configDir, name string) ([]string, error) {
	record, err := readPackRecord(configDir, name)
	if err != nil {
		return nil, err
	}

	adapterDir := filepath.Join(configDir, "adapters")
	var removed []string
	for _, file := range record.Files {
		target := filepath.Join(adapterDir, file)
		if err := os.Remove(target); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return removed, fmt.Errorf("remove %s: %w", target, err)
		}
		removed = append(removed, file)
	}
	if err := os.Remove(filepath.Join(PacksDir(configDir), name+".json")); err != nil {
		return removed, fmt.Errorf("remove the pack record: %w", err)
	}
	return removed, nil
}

func readPackRecord(configDir, name string) (PackRecord, error) {
	if !validPackName(name) {
		return PackRecord{}, fmt.Errorf("%q: %w", name, ErrNoPack)
	}
	payload, err := os.ReadFile(filepath.Join(PacksDir(configDir), name+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return PackRecord{}, fmt.Errorf("%s: %w", name, ErrNoPack)
	}
	if err != nil {
		return PackRecord{}, fmt.Errorf("read the pack record: %w", err)
	}
	var record PackRecord
	if err := json.Unmarshal(payload, &record); err != nil {
		return PackRecord{}, fmt.Errorf("%s: the pack record cannot be read: %w", name, err)
	}
	return record, nil
}

// ListPacks reports the packs on disk, in name order, with one problem line per
// record that cannot be read: a corrupt receipt must be visible, not silent.
func ListPacks(configDir string) ([]PackRecord, []string) {
	dir := PacksDir(configDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, []string{fmt.Sprintf("read the pack directory: %v", err)}
	}

	var (
		records  []PackRecord
		problems []string
	)
	for _, entry := range entries {
		name := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		record, err := readPackRecord(configDir, name)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Manifest.Name < records[j].Manifest.Name })
	return records, problems
}
