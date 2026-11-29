package agent

import (
	"strings"
	"testing"
)

func TestTheOfficialPresetsDecode(t *testing.T) {
	official, problems := officialPresets()
	if len(problems) > 0 {
		t.Fatalf("embedded presets carry problems: %v", problems)
	}
	if len(official) < 2 {
		t.Fatalf("this build ships %d official presets, want the domestic pair", len(official))
	}

	seen := make(map[string]Preset, len(official))
	for _, preset := range official {
		if _, dup := seen[preset.ID]; dup {
			t.Fatalf("preset id %q is declared twice", preset.ID)
		}
		seen[preset.ID] = preset
		if preset.source != BuiltinSource {
			t.Fatalf("%s came from %q, want %q", preset.ID, preset.source, BuiltinSource)
		}
		if preset.Mode != "acp" {
			t.Fatalf("%s is a %s preset, want acp", preset.ID, preset.Mode)
		}
	}

	zcode, ok := seen["zcode"]
	if !ok {
		t.Fatal("zcode is not shipped")
	}
	if zcode.Command != "zcode-acp" {
		t.Fatalf("zcode command = %q", zcode.Command)
	}

	codebuddy, ok := seen["codebuddy"]
	if !ok {
		t.Fatal("codebuddy is not shipped")
	}
	if codebuddy.Install.Npx == nil || !strings.Contains(codebuddy.Install.Npx.Package, "codebuddy-code@") {
		t.Fatalf("codebuddy recipe = %+v", codebuddy.Install)
	}
	if err := codebuddy.Install.Validate(); err != nil {
		t.Fatalf("codebuddy recipe does not validate: %v", err)
	}
}

func TestAUserAdapterOverridesAnOfficialPreset(t *testing.T) {
	c := newCatalog(t)
	writeAdapter(t, c.dir, "zcode.json", `{"id":"zcode","command":"zcode-elsewhere"}`)
	c.load()

	list := c.List()
	entry := entryFor(t, list, "zcode")
	if entry.Command != "zcode-elsewhere" {
		t.Fatalf("override did not win: %+v", entry)
	}
	if entry.Source != "zcode.json" {
		t.Fatalf("source = %q, want the adapter file", entry.Source)
	}
	// The preset it replaced keeps the fields the override left out.
	if entry.Name != "ZCode" {
		t.Fatalf("name = %q, want the inherited ZCode", entry.Name)
	}
}

func TestAnOfficialPresetCannotShadowAUserAdapter(t *testing.T) {
	// The catalog reads the user's files after the embedded ones, so a user
	// adapter with a fresh id lands in the picker beside them, not under them.
	c := newCatalog(t)
	writeAdapter(t, c.dir, "local-agent.json", `{"command": "local-agent"}`)
	c.load()

	list := c.List()
	entry := entryFor(t, list, "local-agent")
	if entry.Source != "local-agent.json" {
		t.Fatalf("source = %q", entry.Source)
	}
	if len(list.Problems) != 0 {
		t.Fatalf("problems = %q", list.Problems)
	}
}
