package remote

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/f1shsmell/flotilla/internal/ipc"
)

// The device book is the pairing decision, recorded as keys rather than a
// list of promises: pairing issues one 256-bit code per device, the code is
// the credential on every lane (relay and LAN alike), and removing the entry
// kills the code on both at once. A device's name and id are display only;
// authority lives in the code and nowhere else.

// ErrNoDevice reports a device id the pairing table does not hold.
var ErrNoDevice = errors.New("devices: no such device")

// DeviceCodeLen is the code's entropy: 256 bits, the whole credential. It is
// generated once per pairing and shown as groups a person can compare.
const DeviceCodeLen = 32

// Device is one paired device: the name a person typed, an id to refer to it
// by, and the code that is its credential. The code is stored whole — the
// PAKE folds it into its key derivation, so the agent needs every byte — and
// the file it lives in is ACL-restricted like a token file.
type Device struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Code     string `json:"code"`
	Created  string `json:"created"`
	LastSeen string `json:"last_seen,omitempty"`
}

// DeviceBook is the pairing table under one state root.
type DeviceBook struct {
	dir string
}

// NewDeviceBook opens the table rooted at dir. Nothing is written until a
// device is paired.
func NewDeviceBook(dir string) *DeviceBook {
	return &DeviceBook{dir: dir}
}

// List returns the devices in name order, codes and all: the manager page
// shows what it holds, and a re-pair of the same device needs the old code to
// be told apart from the new one.
func (b *DeviceBook) List() []Device {
	devices, err := b.read()
	if err != nil {
		return nil
	}
	sort.Slice(devices, func(i, j int) bool { return devices[i].Name < devices[j].Name })
	return devices
}

// Pair issues a fresh code for one device and records it. The name is what
// the person typed; two devices may share one, because the id and the code
// are what authority reads.
func (b *DeviceBook) Pair(name string) (Device, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 || strings.ContainsAny(name, "\\/\n") {
		return Device{}, fmt.Errorf("device name %q: %w", name, ErrBadRemote)
	}

	code := make([]byte, DeviceCodeLen)
	if _, err := rand.Read(code); err != nil {
		return Device{}, fmt.Errorf("generate a pairing code: %w", err)
	}

	device := Device{
		ID:      newDeviceID(),
		Name:    name,
		Code:    base64.RawURLEncoding.EncodeToString(code),
		Created: time.Now().UTC().Format(time.RFC3339),
	}

	devices, err := b.read()
	if err != nil {
		return Device{}, err
	}
	devices = append(devices, device)
	if err := b.write(devices); err != nil {
		return Device{}, err
	}
	return device, nil
}

// Remove takes one device's code away: every lane that checks a code checks
// this table, so the code dies everywhere at once and nothing else does.
func (b *DeviceBook) Remove(id string) error {
	devices, err := b.read()
	if err != nil {
		return err
	}
	kept := devices[:0]
	found := false
	for _, d := range devices {
		if d.ID == id {
			found = true
			continue
		}
		kept = append(kept, d)
	}
	if !found {
		return fmt.Errorf("%s: %w", id, ErrNoDevice)
	}
	return b.write(kept)
}

// Reset clears the whole table: every device's code dies, and the desktop is
// back to pairing nobody.
func (b *DeviceBook) Reset() error {
	return b.write(nil)
}

// Authorize reports whether a presented code names a paired device, spending
// a constant-time comparison so a presented code is not a timing oracle. The
// caller records the last-seen time separately, when the connection proves
// itself beyond the code.
func (b *DeviceBook) Authorize(presented string) (Device, bool) {
	presented = strings.TrimSpace(presented)
	for _, device := range b.List() {
		if subtle.ConstantTimeCompare([]byte(device.Code), []byte(presented)) == 1 {
			return device, true
		}
	}
	return Device{}, false
}

// Touch records that a device answered, which is the only thing the manager
// page knows about reachability — a display fact, never an authority.
func (b *DeviceBook) Touch(id string) error {
	devices, err := b.read()
	if err != nil {
		return err
	}
	for i, device := range devices {
		if device.ID == id {
			devices[i].LastSeen = time.Now().UTC().Format(time.RFC3339)
			return b.write(devices)
		}
	}
	return fmt.Errorf("%s: %w", id, ErrNoDevice)
}

func newDeviceID() string {
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		// An id collision without entropy is worse than a longer id: fall back
		// to time, which at least never repeats.
		return strings.ReplaceAll(time.Now().UTC().Format("150405.000000000"), ".", "")
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func (b *DeviceBook) read() ([]Device, error) {
	payload, err := os.ReadFile(b.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the device table: %w", err)
	}
	var devices []Device
	if err := json.Unmarshal(payload, &devices); err != nil {
		return nil, fmt.Errorf("decode the device table: %w", err)
	}
	return devices, nil
}

func (b *DeviceBook) write(devices []Device) error {
	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return fmt.Errorf("create the remote directory: %w", err)
	}
	payload, err := json.MarshalIndent(devices, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the device table: %w", err)
	}
	if err := ipc.WriteTokenFile(b.path()+".tmp", string(payload)); err != nil {
		return fmt.Errorf("write the device table: %w", err)
	}
	if err := os.Rename(b.path()+".tmp", b.path()); err != nil {
		return fmt.Errorf("store the device table: %w", err)
	}
	return nil
}

func (b *DeviceBook) path() string {
	return filepath.Join(b.dir, "devices.json")
}

// PairingURI is the machine-readable half of a pairing display: one link a
// phone can paste or scan. The payload is versioned base64url of JSON, so a
// lane that learns to carry LAN candidates extends the object without
// changing the envelope.
func PairingURI(device Device) string {
	payload, err := json.Marshal(map[string]string{
		"v":    "1",
		"name": device.Name,
		"code": device.Code,
	})
	if err != nil {
		return ""
	}
	return "flotilla://pair/v1?d=" + base64.RawURLEncoding.EncodeToString(payload)
}

// ParsePairingURI decodes a link back to its code, the way a phone reads
// one. A link this build cannot parse returns no code, never a guess.
func ParsePairingURI(uri string) (name, code string, err error) {
	const prefix = "flotilla://pair/v1?d="
	if !strings.HasPrefix(uri, prefix) {
		return "", "", fmt.Errorf("not a flotilla pairing link: %w", ErrBadRemote)
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(uri, prefix))
	if err != nil {
		return "", "", fmt.Errorf("decode the pairing payload: %w", err)
	}
	var body struct {
		V    string `json:"v"`
		Name string `json:"name"`
		Code string `json:"code"`
	}
	if err := json.Unmarshal(payload, &body); err != nil || body.V != "1" || body.Code == "" {
		return "", "", fmt.Errorf("read the pairing payload: %w", ErrBadRemote)
	}
	return body.Name, body.Code, nil
}

// GroupedCode spells a code the way a person compares it: groups of four
// base64url characters, so a screen can be checked against a camera capture.
func GroupedCode(device Device) string {
	var groups []string
	for i := 0; i < len(device.Code); i += 4 {
		end := i + 4
		if end > len(device.Code) {
			end = len(device.Code)
		}
		groups = append(groups, device.Code[i:end])
	}
	return strings.Join(groups, " ")
}
