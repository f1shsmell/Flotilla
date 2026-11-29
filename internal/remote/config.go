// Package remote is the address book, the SSH forward and the supervisor for
// the daemons that run on other machines. The model is side by side, not a
// proxy: every (host, workspace) runs its own daemon, and a client reaches it
// through a local loopback forward with the same handshake and token a pipe
// serves. This package holds the tunnel and watches its health; it never
// re-implements anything the far daemon can answer for itself.
package remote

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ErrBadRemote reports a remote definition this build would not dial.
var ErrBadRemote = errors.New("remote: invalid definition")

// ErrNoRemote reports a remote name the address book does not hold.
var ErrNoRemote = errors.New("remote: no such remote")

// ErrExists reports an add that would overwrite a remote already configured.
var ErrExists = errors.New("remote: already configured")

// nameCharset is what a remote's name may hold: it keys the address book, the
// token file and the session-id prefix a client sees.
var nameCharset = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// Remote is one far daemon: the SSH machine that carries it, the workspace it
// serves, and the endpoint on that machine the forward aims at.
type Remote struct {
	// Name is the local handle: what `flt remote` commands, the GUI segment
	// header and a machine-scoped session id spell.
	Name string `json:"name"`
	// Target is the SSH destination, `user@host` or a host alias from the
	// user's own ssh config. It is passed to ssh verbatim; nothing here
	// second-guesses an alias.
	Target string `json:"target"`
	// Workspace is the directory on the far machine this daemon serves, as the
	// far machine spells it. It reaches the remote only as a bootstrap
	// argument, never as a path this build opens.
	Workspace string `json:"workspace"`
	// Port is the loopback port the far daemon listens on. A daemon started by
	// the bootstrap writes the one it chose; a daemon started by hand names it
	// here. Zero means the bootstrap has not read it back yet.
	Port int `json:"port,omitempty"`
}

// Validate refuses a definition no dial could use.
func (r Remote) Validate() error {
	if !nameCharset.MatchString(r.Name) {
		return fmt.Errorf("name %q: %w", r.Name, ErrBadRemote)
	}
	if strings.TrimSpace(r.Target) == "" || strings.ContainsAny(r.Target, " \t\"'") {
		return fmt.Errorf("%s: target %q: %w", r.Name, r.Target, ErrBadRemote)
	}
	if strings.TrimSpace(r.Workspace) == "" {
		return fmt.Errorf("%s: no workspace: %w", r.Name, ErrBadRemote)
	}
	if r.Port < 0 || r.Port > 65535 {
		return fmt.Errorf("%s: port %d: %w", r.Name, r.Port, ErrBadRemote)
	}
	return nil
}

// Book is the address book under one state root: remotes.json for the
// definitions, one token file per remote, and one managed known_hosts for
// every machine this build has been told to trust.
type Book struct {
	dir string
}

// NewBook opens the address book rooted at dir. Nothing is created until a
// remote is added.
func NewBook(dir string) *Book {
	return &Book{dir: dir}
}

// List returns the remotes in name order.
func (b *Book) List() ([]Remote, error) {
	remotes, err := b.read()
	if err != nil {
		return nil, err
	}
	return remotes, nil
}

// Find returns one remote by name.
func (b *Book) Find(name string) (Remote, error) {
	remotes, err := b.read()
	if err != nil {
		return Remote{}, err
	}
	for _, r := range remotes {
		if r.Name == name {
			return r, nil
		}
	}
	return Remote{}, fmt.Errorf("%s: %w", name, ErrNoRemote)
}

// Add appends a definition. A name already configured is refused: the address
// book is the source the supervisor and the token files key on, and a silent
// replace would orphan both.
func (b *Book) Add(r Remote) error {
	if err := r.Validate(); err != nil {
		return err
	}
	remotes, err := b.read()
	if err != nil {
		return err
	}
	for _, existing := range remotes {
		if existing.Name == r.Name {
			return fmt.Errorf("%s: %w", r.Name, ErrExists)
		}
	}
	remotes = append(remotes, r)
	return b.write(remotes)
}

// Set replaces one remote's definition in place, keeping its position.
func (b *Book) Set(r Remote) error {
	if err := r.Validate(); err != nil {
		return err
	}
	remotes, err := b.read()
	if err != nil {
		return err
	}
	for i := range remotes {
		if remotes[i].Name == r.Name {
			remotes[i] = r
			return b.write(remotes)
		}
	}
	return fmt.Errorf("%s: %w", r.Name, ErrNoRemote)
}

// Remove takes a remote out of the book and deletes its token file. The
// forward, if one is running, learns it from its owner, not from the file.
func (b *Book) Remove(name string) error {
	remotes, err := b.read()
	if err != nil {
		return err
	}
	kept := remotes[:0]
	found := false
	for _, r := range remotes {
		if r.Name == name {
			found = true
			continue
		}
		kept = append(kept, r)
	}
	if !found {
		return fmt.Errorf("%s: %w", name, ErrNoRemote)
	}
	if err := b.write(kept); err != nil {
		return err
	}
	if err := os.Remove(b.tokenPath(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the token file: %w", err)
	}
	return nil
}

// TokenPath is where one remote's daemon token lives, ACL-restricted like the
// local one. It is a path, not a token: the file is written by whoever starts
// the remote daemon or reads its bootstrap, and read by whoever dials.
func (b *Book) TokenPath(name string) string {
	return b.tokenPath(name)
}

func (b *Book) tokenPath(name string) string {
	return filepath.Join(b.dir, name+".token")
}

// KnownHostsPath is the managed known_hosts file every remote connection is
// pinned to. The system's own file stays the read-only reference ssh consults
// by default; this one is the file whose change is this build's decision.
func (b *Book) KnownHostsPath() string {
	return filepath.Join(b.dir, "known_hosts")
}

func (b *Book) read() ([]Remote, error) {
	payload, err := os.ReadFile(filepath.Join(b.dir, "remotes.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the address book: %w", err)
	}
	var remotes []Remote
	if err := json.Unmarshal(payload, &remotes); err != nil {
		return nil, fmt.Errorf("decode the address book: %w: %w", err, ErrBadRemote)
	}
	for _, r := range remotes {
		if err := r.Validate(); err != nil {
			return nil, err
		}
	}
	return remotes, nil
}

func (b *Book) write(remotes []Remote) error {
	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return fmt.Errorf("create the remote directory: %w", err)
	}
	payload, err := json.MarshalIndent(remotes, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the address book: %w", err)
	}
	path := filepath.Join(b.dir, "remotes.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return fmt.Errorf("write the address book: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("store the address book: %w", err)
	}
	return nil
}
