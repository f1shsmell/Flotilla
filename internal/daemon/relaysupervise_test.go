package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/f1shsmell/flotilla/internal/remote"
)

// The supervision tests drive the supervisor with an injected spawn, which is
// how its scheduling — spawn while paired, backoff after death, idle when the
// table empties — is held without real children.

func seedDevices(t *testing.T, dir string, names ...string) {
	t.Helper()
	book := remote.NewDeviceBook(dir)
	for _, name := range names {
		if _, err := book.Pair(name); err != nil {
			t.Fatalf("pair %q: %v", name, err)
		}
	}
}

// countingSpawn answers a spawn that lives until its context ends, counting
// the runs so a test can hold the supervisor to one-at-a-time.
func countingSpawn(runs *int, mu *sync.Mutex) func(context.Context) error {
	return func(ctx context.Context) error {
		mu.Lock()
		*runs++
		mu.Unlock()
		<-ctx.Done()
		return nil
	}
}

func TestTheSupervisorSpawnsWhileADeviceIsPaired(t *testing.T) {
	dir := t.TempDir()
	seedDevices(t, dir, "pixel 9")

	var (
		mu   sync.Mutex
		runs int
	)
	sup := &relaySupervisor{
		binary: "stand-in",
		book:   remote.NewDeviceBook(dir),
		spawn:  countingSpawn(&runs, &mu),
	}
	sup.log = discardLogger()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go sup.loop(ctx)

	deadline := time.Now().Add(waitFor)
	for {
		mu.Lock()
		n := runs
		mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the supervisor ran the agent %d times, want one", n)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// One at a time: the spawn lives until the context ends, so no second run
	// should start while the first holds.
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	n := runs
	mu.Unlock()
	if n != 1 {
		t.Fatalf("the supervisor stacked %d runs", n)
	}
}

func TestTheSupervisorRestartsAfterADeath(t *testing.T) {
	dir := t.TempDir()
	seedDevices(t, dir, "pixel 9")

	var (
		mu   sync.Mutex
		runs int
	)
	sup := &relaySupervisor{
		binary: "stand-in",
		book:   remote.NewDeviceBook(dir),
		spawn: func(ctx context.Context) error {
			mu.Lock()
			runs++
			mu.Unlock()
			// Die at once, which is what a crashed agent does.
			return context.Canceled
		},
	}
	sup.log = discardLogger()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go sup.loop(ctx)

	// A dying agent is restarted: the runs keep climbing.
	deadline := time.Now().Add(waitFor)
	for {
		mu.Lock()
		n := runs
		mu.Unlock()
		if n >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a dying agent was restarted %d times, want it kept alive", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTheSupervisorGoesIdleWhenTheTableEmpties(t *testing.T) {
	dir := t.TempDir()
	seedDevices(t, dir, "pixel 9")

	var (
		mu   sync.Mutex
		runs int
	)
	sup := &relaySupervisor{
		binary: "stand-in",
		book:   remote.NewDeviceBook(dir),
		resume: make(chan struct{}, 1),
	}
	sup.log = discardLogger()

	// The spawn ends at once and records itself, so the test can flip the
	// table between runs.
	spawned := make(chan struct{}, 8)
	sup.spawn = func(ctx context.Context) error {
		mu.Lock()
		runs++
		mu.Unlock()
		spawned <- struct{}{}
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go sup.loop(ctx)

	<-spawned

	// Empty the table: the supervisor goes idle instead of spawning again.
	book := remote.NewDeviceBook(dir)
	devices := book.List()
	for _, device := range devices {
		if err := book.Remove(device.ID); err != nil {
			t.Fatalf("remove: %v", err)
		}
	}
	sup.resume <- struct{}{}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := runs
		mu.Unlock()
		if n > 1 {
			t.Fatalf("the supervisor spawned %d times with no devices paired", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPairingWakesTheSupervisor(t *testing.T) {
	dir := t.TempDir()
	seedDevices(t, dir, "pixel 9")

	var (
		mu   sync.Mutex
		runs int
	)
	sup := &relaySupervisor{
		binary: "stand-in",
		book:   remote.NewDeviceBook(dir),
		resume: make(chan struct{}, 1),
	}
	sup.log = discardLogger()

	spawned := make(chan struct{}, 8)
	sup.spawn = func(context.Context) error {
		mu.Lock()
		runs++
		mu.Unlock()
		spawned <- struct{}{}
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go sup.loop(ctx)

	<-spawned

	// Empty the table, then pair again through the wake path: the supervisor
	// answers the resume signal by spawning again.
	book := remote.NewDeviceBook(dir)
	for _, device := range book.List() {
		if err := book.Remove(device.ID); err != nil {
			t.Fatal(err)
		}
	}
	sup.resume <- struct{}{}
	time.Sleep(100 * time.Millisecond)

	if _, err := book.Pair("tablet"); err != nil {
		t.Fatal(err)
	}
	sup.resume <- struct{}{}

	select {
	case <-spawned:
	case <-time.After(waitFor):
		t.Fatal("pairing again never restarted the agent")
	}
}
