package agent

import (
	"embed"
	"fmt"
	"io/fs"
	"strings"
)

//go:embed presets/*.json
var presetsFS embed.FS

// officialPresets decodes the adapter files this build ships inside the binary.
// They are data, not code: a domestic agent lands as a JSON file a contributor
// edits, read by the same strict decoder as a user's adapter file, so an
// unknown field fails here instead of shipping an agent that looks busy while
// it waits. A file that cannot define an agent is reported and skipped, like
// loadAdapters treats a bad user file: one bad preset must not empty the picker.
func officialPresets() ([]Preset, []string) {
	entries, err := fs.ReadDir(presetsFS, "presets")
	if err != nil {
		return nil, []string{fmt.Sprintf("read the embedded presets: %v", err)}
	}

	var (
		out      []Preset
		problems []string
	)
	for _, entry := range entries {
		name := entry.Name()
		payload, err := presetsFS.ReadFile("presets/" + name)
		if err != nil {
			problems = append(problems, fmt.Sprintf("read preset %q: %v", name, err))
			continue
		}
		preset, err := decodeAdapter(payload)
		if err != nil {
			problems = append(problems, fmt.Sprintf("preset %q: %v", name, err))
			continue
		}
		// The file name is the id an adapter does not name itself by, the same
		// convention readAdapter applies to a file on disk.
		if strings.TrimSpace(preset.ID) == "" {
			preset.ID = strings.TrimSuffix(name, ".json")
		}
		if err := normalize(&preset); err != nil {
			problems = append(problems, fmt.Sprintf("preset %q: %v", name, err))
			continue
		}
		preset.source = BuiltinSource
		out = append(out, preset)
	}
	return out, problems
}

// OfficialPresets returns the adapter files this build ships as data, with any
// problem found reading them. The daemon skips a bad file the way it skips a
// bad user adapter; a release test refuses to ship one.
func OfficialPresets() ([]Preset, []string) { return officialPresets() }
