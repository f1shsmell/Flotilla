package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/f1shsmell/flotilla/internal/version"
)

const (
	packManifest = `{"name":"demo","version":"1.0.0","agents":["demo.json"]}`
	packAdapter  = `{"id":"packagent","name":"Pack Agent","command":"packagent","mode":"acp"}`
)

func writePackZip(t *testing.T, files map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pack.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for name, body := range files {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func seedPackHome(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("FLT_HOME", root)
	t.Setenv("FLT_CHANNEL", "")
	_ = version.Channel
	return root
}

func TestPackInstallAsksAndThenWrites(t *testing.T) {
	root := seedPackHome(t)
	pack := writePackZip(t, map[string]string{
		"manifest.json": packManifest,
		"demo.json":     packAdapter,
	})

	// A closed stdin reads as a no: the refusal is an error, and nothing is written.
	err := packCommand([]string{"install", pack}, false, strings.NewReader(""), bytes.NewBuffer(nil))
	if err == nil || !strings.Contains(err.Error(), "no confirmation") {
		t.Fatalf("want the no-consent refusal, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "config", "adapters", "demo.json")); err == nil {
		t.Fatal("nothing may be written without consent")
	}

	if err := packCommand([]string{"install", "--yes", pack}, false, nil, bytes.NewBuffer(nil)); err != nil {
		t.Fatalf("install: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "config", "adapters", "demo.json")); err != nil {
		t.Fatalf("the adapter did not land: %v", err)
	}
}

func TestPackInstallJSONNeedsYes(t *testing.T) {
	seedPackHome(t)
	pack := writePackZip(t, map[string]string{
		"manifest.json": packManifest,
		"demo.json":     packAdapter,
	})

	err := packCommand([]string{"install", pack}, true, nil, bytes.NewBuffer(nil))
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("want the --yes refusal, got %v", err)
	}
	_ = pack
}

func TestPackListPrintsTheReceipt(t *testing.T) {
	seedPackHome(t)
	pack := writePackZip(t, map[string]string{
		"manifest.json": packManifest,
		"demo.json":     packAdapter,
	})
	if err := packCommand([]string{"install", "--yes", pack}, false, nil, bytes.NewBuffer(nil)); err != nil {
		t.Fatal(err)
	}

	out := &bytes.Buffer{}
	if err := packCommand([]string{"list"}, false, nil, out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "demo 1.0.0") || !strings.Contains(out.String(), "demo.json") {
		t.Fatalf("list = %q", out.String())
	}

	out = &bytes.Buffer{}
	if err := packCommand([]string{"list"}, true, nil, out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"packs"`) {
		t.Fatalf("json list = %q", out.String())
	}
}

func TestPackRemoveTakesOutWhatTheReceiptLists(t *testing.T) {
	root := seedPackHome(t)
	pack := writePackZip(t, map[string]string{
		"manifest.json": packManifest,
		"demo.json":     packAdapter,
	})
	if err := packCommand([]string{"install", "--yes", pack}, false, nil, bytes.NewBuffer(nil)); err != nil {
		t.Fatal(err)
	}

	err := packCommand([]string{"rm", "demo"}, false, strings.NewReader(""), bytes.NewBuffer(nil))
	if err == nil || !strings.Contains(err.Error(), "no confirmation") {
		t.Fatalf("want the no-consent refusal, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "config", "adapters", "demo.json")); err != nil {
		t.Fatal("a refused removal must not touch the adapter")
	}

	if err := packCommand([]string{"rm", "--yes", "demo"}, false, nil, bytes.NewBuffer(nil)); err != nil {
		t.Fatalf("rm: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "config", "adapters", "demo.json")); err == nil {
		t.Fatal("the adapter is still there")
	}

	err = packCommand([]string{"rm", "--yes", "demo"}, false, nil, bytes.NewBuffer(nil))
	if err == nil || !strings.Contains(err.Error(), "no such pack") {
		t.Fatalf("want no-such-pack, got %v", err)
	}
}
