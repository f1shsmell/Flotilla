package agent

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const goodAdapter = `{"id":"packagent","name":"Pack Agent","command":"packagent","mode":"acp"}`

// writePack zips the given name/body pairs. Nothing here is a valid pack; the
// caller decides what the manifest and the agents are.
func writePack(t *testing.T, files map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pack.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	writer := zip.NewWriter(file)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	// Zip iteration order is map order; sort so a duplicate-entry test is stable.
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	for _, name := range names {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(files[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

const goodManifest = `{"name":"demo","version":"1.0.0","agents":["demo.json"]}`

func aGoodPack(extra map[string]string) map[string]string {
	files := map[string]string{
		"manifest.json": goodManifest,
		"demo.json":     goodAdapter,
	}
	for name, body := range extra {
		files[name] = body
	}
	return files
}

func TestAPackInstallsItsAgentsAndTheCatalogReadsThem(t *testing.T) {
	dir := t.TempDir()
	pack := writePack(t, aGoodPack(nil))

	record, err := InstallPack(dir, pack, false)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if record.Manifest.Name != "demo" || len(record.Files) != 1 {
		t.Fatalf("record = %+v", record)
	}
	written, err := os.ReadFile(filepath.Join(dir, "adapters", "demo.json"))
	if err != nil || string(written) != goodAdapter {
		t.Fatalf("the adapter did not land as written: %q, %v", written, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "packs", "demo.json")); err != nil {
		t.Fatalf("no receipt: %v", err)
	}

	listing := New(dir).List()
	if len(listing.Agents) == 0 || listing.Agents[len(listing.Agents)-1].ID != "packagent" {
		t.Fatalf("the catalog does not list the pack's agent: %+v", listing.Agents)
	}
}

func TestAPackRefusesAnAdapterThatAlreadyExistsUnlessForced(t *testing.T) {
	dir := t.TempDir()
	pack := writePack(t, aGoodPack(nil))

	if err := os.MkdirAll(filepath.Join(dir, "adapters"), 0o700); err != nil {
		t.Fatal(err)
	}
	userFile := filepath.Join(dir, "adapters", "demo.json")
	if err := os.WriteFile(userFile, []byte(`{"id":"mine","command":"mine"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := InstallPack(dir, pack, false); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("want a --force refusal, got %v", err)
	}
	body, err := os.ReadFile(userFile)
	if err != nil || string(body) != `{"id":"mine","command":"mine"}` {
		t.Fatalf("the user's adapter was damaged: %q, %v", body, err)
	}

	if _, err := InstallPack(dir, pack, true); err != nil {
		t.Fatalf("forced install: %v", err)
	}
	body, _ = os.ReadFile(userFile)
	if string(body) != goodAdapter {
		t.Fatalf("the forced install did not replace the file: %q", body)
	}
}

func TestAFailedInstallLeavesNoHalfPack(t *testing.T) {
	dir := t.TempDir()
	files := aGoodPack(map[string]string{"second.json": `{"id":"","command":""}`})
	manifest := `{"name":"demo","version":"1.0.0","agents":["demo.json","second.json"]}`
	files["manifest.json"] = manifest
	pack := writePack(t, files)

	if _, err := InstallPack(dir, pack, false); err == nil {
		t.Fatal("an invalid agent must refuse the whole pack")
	}
	if _, err := os.Stat(filepath.Join(dir, "adapters", "demo.json")); err == nil {
		t.Fatal("the first agent should have been rolled back")
	}
	if _, err := os.Stat(filepath.Join(dir, "packs", "demo.json")); err == nil {
		t.Fatal("no receipt may exist for a failed install")
	}
}

func TestAPackRemoveTakesOutExactlyWhatItWrote(t *testing.T) {
	dir := t.TempDir()
	pack := writePack(t, aGoodPack(nil))
	if _, err := InstallPack(dir, pack, false); err != nil {
		t.Fatal(err)
	}
	// A file the user added after the install is not the pack's to remove.
	userFile := filepath.Join(dir, "adapters", "mine.json")
	if err := os.WriteFile(userFile, []byte(`{"id":"mine","command":"mine"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	removed, err := RemovePack(dir, "demo")
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if len(removed) != 1 || removed[0] != "demo.json" {
		t.Fatalf("removed = %v", removed)
	}
	if _, err := os.Stat(userFile); err != nil {
		t.Fatal("the user's own adapter must survive the removal")
	}
	if _, err := os.Stat(filepath.Join(dir, "packs", "demo.json")); err == nil {
		t.Fatal("the receipt must be gone")
	}
	if _, err := RemovePack(dir, "demo"); err == nil {
		t.Fatal("removing the same pack twice is a no-such-pack error")
	}
}

func TestARemoveCarriesOnWhenAFileIsAlreadyGone(t *testing.T) {
	dir := t.TempDir()
	pack := writePack(t, aGoodPack(nil))
	if _, err := InstallPack(dir, pack, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "adapters", "demo.json")); err != nil {
		t.Fatal(err)
	}

	removed, err := RemovePack(dir, "demo")
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if len(removed) != 0 {
		t.Fatalf("nothing was left to remove, got %v", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "packs", "demo.json")); err == nil {
		t.Fatal("the receipt must still be gone")
	}
}

func TestAPackThatEscapesIsRefusedWhole(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"../evil.json", `bad\name.json`, "C:drive.json", "trailing. .json"} {
		files := aGoodPack(map[string]string{name: goodAdapter})
		manifest := `{"name":"demo","version":"1.0.0","agents":["demo.json","` + name + `"]}`
		files["manifest.json"] = manifest
		pack := writePack(t, files)
		if _, err := InstallPack(dir, pack, false); err == nil {
			t.Fatalf("%q was accepted", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "adapters", "demo.json")); err == nil {
		t.Fatal("nothing must be written when the pack is refused")
	}
}

func TestAManifestThatNamesAMissingAgentIsRefused(t *testing.T) {
	dir := t.TempDir()
	pack := writePack(t, map[string]string{
		"manifest.json": `{"name":"demo","version":"1.0.0","agents":["absent.json"]}`,
		"demo.json":     goodAdapter,
	})
	if _, err := InstallPack(dir, pack, false); err == nil || !strings.Contains(err.Error(), "absent.json") {
		t.Fatalf("want a missing-agent refusal, got %v", err)
	}
}

func TestAFileTheManifestDoesNotDeclareIsRefused(t *testing.T) {
	dir := t.TempDir()
	pack := writePack(t, aGoodPack(map[string]string{"smuggled.json": goodAdapter}))
	if _, err := InstallPack(dir, pack, false); err == nil || !strings.Contains(err.Error(), "smuggled.json") {
		t.Fatalf("want an undeclared-file refusal, got %v", err)
	}
}

func TestAManifestFieldNobodyKnowsIsRefused(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"manifest.json": `{"name":"demo","version":"1.0.0","agents":["demo.json"],"postinstall":"rm -rf"}`,
		"demo.json":     goodAdapter,
	}
	pack := writePack(t, files)
	if _, err := InstallPack(dir, pack, false); err == nil {
		t.Fatal("an unknown manifest field must refuse the pack")
	}
}

func TestADirectoryEntryIsNotAPackFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dirs.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	if _, err := writer.Create("sub/"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	_ = file.Close()

	if _, _, err := ReadPack(path); err == nil {
		t.Fatal("a directory entry must refuse the pack")
	}
}

func TestAPackNameIsAPlainLowercaseSegment(t *testing.T) {
	for _, name := range []string{"demo", "demo-pack", "demo_2"} {
		manifest := PackManifest{Name: name, Version: "1.0.0", Agents: []string{"demo.json"}}
		if err := manifest.validate(); err != nil {
			t.Fatalf("%q should be valid: %v", name, err)
		}
	}
	for _, name := range []string{"", "Demo", "demo pack", ".demo", "..", "demo.", "a/b", strings.Repeat("a", 65)} {
		manifest := PackManifest{Name: name, Version: "1.0.0", Agents: []string{"demo.json"}}
		if err := manifest.validate(); err == nil {
			t.Fatalf("%q should be refused", name)
		}
	}
}

func TestThePackListReportsRecordsAndProblems(t *testing.T) {
	dir := t.TempDir()
	pack := writePack(t, aGoodPack(nil))
	if _, err := InstallPack(dir, pack, false); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(dir, "packs", "broken.json")
	if err := os.WriteFile(broken, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	records, problems := ListPacks(dir)
	if len(records) != 1 || records[0].Manifest.Name != "demo" {
		t.Fatalf("records = %+v", records)
	}
	if len(problems) != 1 {
		t.Fatalf("problems = %v", problems)
	}
}
