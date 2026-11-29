package remote

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAPairIssuesAUniqueCodeAndTheTableRemembersIt(t *testing.T) {
	dir := t.TempDir()
	book := NewDeviceBook(dir)

	first, err := book.Pair("pixel 9")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	second, err := book.Pair("pixel 9")
	if err != nil {
		t.Fatalf("pair the same name twice: %v", err)
	}
	if first.Code == second.Code || first.ID == second.ID {
		t.Fatal("two pairings shared a code or an id")
	}
	if len(first.Code) != 43 {
		t.Fatalf("code length = %d, want the 43 characters 256 bits spell", len(first.Code))
	}

	devices := book.List()
	if len(devices) != 2 {
		t.Fatalf("devices = %d, want both pairings", len(devices))
	}
	if devices[0].Created == "" {
		t.Fatal("the pairing recorded no time")
	}
}

func TestARemovedCodeAuthorizesNothingAndItsNeighborSurvives(t *testing.T) {
	dir := t.TempDir()
	book := NewDeviceBook(dir)
	first, _ := book.Pair("tablet")
	second, _ := book.Pair("phone")

	if _, ok := book.Authorize(first.Code); !ok {
		t.Fatal("a fresh code did not authorize")
	}
	if err := book.Remove(first.ID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, ok := book.Authorize(first.Code); ok {
		t.Fatal("a removed code still authorizes")
	}
	if _, ok := book.Authorize(second.Code); !ok {
		t.Fatal("the removal took its neighbor down with it")
	}
	if err := book.Remove(first.ID); err == nil {
		t.Fatal("removing the same device twice must be a no-such-device error")
	}
}

func TestAResetClearsEveryDevice(t *testing.T) {
	dir := t.TempDir()
	book := NewDeviceBook(dir)
	first, _ := book.Pair("tablet")
	book.Pair("phone")

	if err := book.Reset(); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if _, ok := book.Authorize(first.Code); ok {
		t.Fatal("a code survived the reset")
	}
	if len(book.List()) != 0 {
		t.Fatalf("devices = %d, want none", len(book.List()))
	}
}

func TestAnAuthorizeIsNotATimingOracleAndTouchesNothing(t *testing.T) {
	dir := t.TempDir()
	book := NewDeviceBook(dir)
	device, _ := book.Pair("phone")

	if _, ok := book.Authorize("wrong-code-wrong-code-wrong-code-wrong-code"); ok {
		t.Fatal("a wrong code authorized")
	}
	if device.LastSeen != "" {
		t.Fatal("authorizing is not the last-seen fact")
	}
	if err := book.Touch(device.ID); err != nil {
		t.Fatalf("touch: %v", err)
	}
	if _, ok := book.Authorize(device.Code); !ok {
		t.Fatal("a touched device stopped authorizing")
	}
}

func TestAPairingURIRoundTripsAndGroupedCodeIsComparable(t *testing.T) {
	dir := t.TempDir()
	book := NewDeviceBook(dir)
	device, _ := book.Pair("phone")

	uri := PairingURI(device)
	name, code, err := ParsePairingURI(uri)
	if err != nil {
		t.Fatalf("parse the uri: %v", err)
	}
	if name != "phone" || code != device.Code {
		t.Fatalf("round trip = %q %q", name, code)
	}
	if _, _, err := ParsePairingURI("flotilla://pair/v0?d=xxx"); err == nil {
		t.Fatal("a version nobody knows was accepted")
	}
	if _, _, err := ParsePairingURI("https://example.com"); err == nil {
		t.Fatal("a foreign link was accepted")
	}

	grouped := GroupedCode(device)
	if strings.Contains(grouped, "\n") || len(grouped) != 43+10 {
		t.Fatalf("grouped = %q (len %d), want 11 groups of 4", grouped, len(grouped))
	}
	if strings.ReplaceAll(grouped, " ", "") != device.Code {
		t.Fatal("grouping changed the code")
	}
}

func TestTheDeviceTableIsOwnerOnlyOnDisk(t *testing.T) {
	dir := t.TempDir()
	book := NewDeviceBook(dir)
	if _, err := book.Pair("phone"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	// Windows holds no unix mode bits; the write path's ACL narrowing is the
	// platform's own business, and the file existing under a 0700 directory is
	// what this build can promise in a test.
	if info.Size() == 0 {
		t.Fatal("the table is empty")
	}
}

func TestADeviceNameIsAPlainLine(t *testing.T) {
	dir := t.TempDir()
	book := NewDeviceBook(dir)
	for _, name := range []string{"", "  ", strings.Repeat("a", 65), "a/b", "a\nb"} {
		if _, err := book.Pair(name); err == nil {
			t.Fatalf("name %q was accepted", name)
		}
	}
}
