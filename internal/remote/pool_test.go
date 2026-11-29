package remote

import (
	"testing"
	"time"

	"github.com/f1shsmell/flotilla/internal/ipc"
)

func TestAPoolRecordsARemoteAndStartsItsForward(t *testing.T) {
	const token = "shared"
	far := startFarDaemon(t, token)
	dir := t.TempDir()

	pinFakeSSH(t)
	pool := NewPool(dir, "test", nil)
	defer pool.Close()

	err := pool.Add(Remote{Name: "build-01", Target: "user@far", Workspace: "/srv/app", Port: portOf(far.addr)}, token)
	if err != nil {
		t.Fatalf("add: %v", err)
	}

	list := pool.List()
	if len(list) != 1 || list[0].Name != "build-01" {
		t.Fatalf("list = %+v", list)
	}
	if list[0].Addr == "" {
		t.Fatal("a started remote reports no forward address")
	}

	// A second definition of the same name is refused: the token file and the
	// supervisor key on the name.
	err = pool.Add(Remote{Name: "build-01", Target: "user@far", Workspace: "/srv/other", Port: portOf(far.addr)}, token)
	if err == nil {
		t.Fatal("adding the same name twice must be refused")
	}
}

func TestAPoolWithoutAPortStaysIdle(t *testing.T) {
	dir := t.TempDir()
	pool := NewPool(dir, "test", nil)
	defer pool.Close()

	if err := pool.Add(Remote{Name: "build-01", Target: "user@far", Workspace: "/srv/app"}, ""); err != nil {
		t.Fatalf("add: %v", err)
	}

	list := pool.List()
	if len(list) != 1 || list[0].State != StateIdle || list[0].Addr != "" {
		t.Fatalf("an unbootstrapped remote = %+v, want idle with no address", list)
	}
}

func TestASettingAPortStartsAnIdleRemote(t *testing.T) {
	const token = "shared"
	far := startFarDaemon(t, token)
	dir := t.TempDir()

	pinFakeSSH(t)
	pool := NewPool(dir, "test", nil)
	defer pool.Close()

	if err := pool.Add(Remote{Name: "build-01", Target: "user@far", Workspace: "/srv/app"}, token); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := pool.Set(Remote{Name: "build-01", Target: "user@far", Workspace: "/srv/app", Port: portOf(far.addr)}); err != nil {
		t.Fatalf("set: %v", err)
	}

	addr, err := pool.ForwardAddr("build-01")
	if err != nil {
		t.Fatalf("forward addr: %v", err)
	}
	if addr.Kind != ipc.TCP || addr.Addr == "" {
		t.Fatalf("addr = %+v", addr)
	}
}

func TestARemovedRemoteLeavesNoForwardBehind(t *testing.T) {
	const token = "shared"
	far := startFarDaemon(t, token)
	dir := t.TempDir()

	pinFakeSSH(t)
	pool := NewPool(dir, "test", nil)
	defer pool.Close()

	if err := pool.Add(Remote{Name: "build-01", Target: "user@far", Workspace: "/srv/app", Port: portOf(far.addr)}, token); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := pool.Remove("build-01"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if list := pool.List(); len(list) != 0 {
		t.Fatalf("list after remove = %+v", list)
	}
	if _, err := pool.ForwardAddr("build-01"); err == nil {
		t.Fatal("a removed remote still answers for a forward")
	}
}

func TestAPoolSurvivesARestartFromTheBook(t *testing.T) {
	const token = "shared"
	far := startFarDaemon(t, token)
	dir := t.TempDir()

	pinFakeSSH(t)
	pool := NewPool(dir, "test", nil)
	if err := pool.Add(Remote{Name: "build-01", Target: "user@far", Workspace: "/srv/app", Port: portOf(far.addr)}, token); err != nil {
		t.Fatalf("add: %v", err)
	}
	pool.Close()

	// The next owner — a restarted daemon — reads the same book and dials the
	// same remote without anyone telling it again.
	next := NewPool(dir, "test", nil)
	defer next.Close()
	next.Start()

	deadline := time.Now().Add(fastWithin)
	for {
		list := next.List()
		if len(list) == 1 && list[0].State == StateLive && list[0].Addr != "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the restarted pool never went live: %+v", next.List())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAPoolTokenLivesInItsOwnFile(t *testing.T) {
	dir := t.TempDir()
	pool := NewPool(dir, "test", nil)
	defer pool.Close()

	if err := pool.Add(Remote{Name: "build-01", Target: "user@far", Workspace: "/srv/app"}, "sekrit"); err != nil {
		t.Fatalf("add: %v", err)
	}

	got, err := pool.Token("build-01")
	if err != nil || got != "sekrit" {
		t.Fatalf("token = %q, %v", got, err)
	}
	if _, err := pool.Token("build-01"); err != nil {
		t.Fatalf("token file unreadable: %v", err)
	}
}
