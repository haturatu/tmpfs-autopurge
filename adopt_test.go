package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const owner = "b3aac781-c948-43bc-bc2c-e64eeff7b35e"

// closedSession creates the files left by a Claude session and returns its
// scratch directory. The returned map controls which sessions are running.
func closedSession(t *testing.T) (string, map[string]bool) {
	t.Helper()
	isolate(t)
	live := map[string]bool{}
	old := liveSessions
	t.Cleanup(func() { liveSessions = old })
	liveSessions = func() (map[string]bool, error) { return live, nil }
	must(t, os.MkdirAll(claudeHome+"/projects/-x", 0700))
	must(t, os.WriteFile(claudeHome+"/projects/-x/"+owner+".jsonl", nil, 0600))
	dir := filepath.Join(claudeTmp(), "s", scratchID(owner))
	must(t, os.MkdirAll(dir+"/scratchpad", 0700))
	must(t, os.WriteFile(dir+"/scratchpad/f", []byte("data"), 0600))
	return dir, live
}
func exists(path string) bool { _, e := os.Lstat(path); return e == nil }

func TestScratchID(t *testing.T) {
	if got := scratchID(owner); got != "757022176482" {
		t.Fatal(got)
	}
}
func TestAdoptLifecycle(t *testing.T) {
	dir, _ := closedSession(t)
	outside := filepath.Join(state, "outside")
	must(t, os.Mkdir(outside, 0700))
	must(t, os.WriteFile(outside+"/keep", nil, 0600))
	must(t, os.Symlink(outside, dir+"/scratchpad/link"))
	later(3)
	expect(t, false, "GRACE")
	if rows, e := records(); e != nil || len(rows) != 0 {
		t.Fatal("preview wrote records", rows, e)
	}
	expect(t, true, "GRACE") // Grace starts when first seen closed.
	later(6)
	expect(t, true, "QUARANTINED")
	if exists(dir) {
		t.Fatal("not moved")
	}
	later(7)
	expect(t, true, "DELETED")
	if !exists(outside + "/keep") {
		t.Fatal("followed a symlink")
	}
	if rows, e := collect(true, ""); e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
}
func TestAdoptRestore(t *testing.T) {
	dir, _ := closedSession(t)
	expect(t, true, "GRACE")
	later(3)
	expect(t, true, "QUARANTINED")
	rows, e := records()
	must(t, e)
	must(t, change(rows[0].ID, "restore"))
	later(9)
	expect(t, true, "PROTECTED")
	if !exists(dir + "/scratchpad/f") {
		t.Fatal("not restored")
	}
}
func TestAdoptGuards(t *testing.T) {
	empty := func(t *testing.T, dir string) {
		t.Helper()
		rows, e := collect(true, "")
		must(t, e)
		if len(rows) != 0 || !exists(dir) {
			t.Fatal(rows)
		}
	}
	t.Run("live", func(t *testing.T) {
		dir, live := closedSession(t)
		live[owner] = true
		later(9)
		empty(t, dir)
	})
	t.Run("no transcript", func(t *testing.T) {
		dir, _ := closedSession(t)
		must(t, os.RemoveAll(claudeHome+"/projects"))
		later(9)
		empty(t, dir)
	})
	t.Run("reopened", func(t *testing.T) {
		dir, live := closedSession(t)
		expect(t, true, "GRACE")
		live[owner] = true
		later(9)
		empty(t, dir)
		delete(live, owner)
		expect(t, true, "GRACE")
	})
	t.Run("unidentified process", func(t *testing.T) {
		dir, _ := closedSession(t)
		expect(t, true, "GRACE")
		liveSessions = func() (map[string]bool, error) { return nil, errors.New("unknown") }
		later(9)
		expect(t, true, "UNKNOWN")
		if !exists(dir) {
			t.Fatal("deleted")
		}
	})
	t.Run("reopened in quarantine", func(t *testing.T) {
		_, live := closedSession(t)
		expect(t, true, "GRACE")
		later(3)
		expect(t, true, "QUARANTINED")
		live[owner] = true
		later(9)
		expect(t, true, "IN_USE")
	})
	t.Run("open file", func(t *testing.T) {
		dir, _ := closedSession(t)
		expect(t, true, "GRACE")
		cmd := exec.Command("sleep", "60")
		cmd.Dir = dir
		must(t, cmd.Start())
		defer func() { cmd.Process.Kill(); cmd.Wait() }()
		later(9)
		expect(t, true, "IN_USE")
	})
}
func TestStale(t *testing.T) {
	isolate(t)
	cfg.Stale = []string{"old-*"}
	cfg.Idle = ""
	must(t, os.WriteFile(tmpRoot+"/old-file", []byte("x"), 0644))
	must(t, os.WriteFile(tmpRoot+"/other", []byte("x"), 0644))
	later(23)
	if rows, e := collect(true, ""); e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
	later(25)
	expect(t, true, "QUARANTINED")
	later(26)
	expect(t, true, "DELETED")
	if exists(tmpRoot+"/old-file") || !exists(tmpRoot+"/other") {
		t.Fatal("wrong entry removed")
	}
}

func TestIdle(t *testing.T) {
	isolate(t)
	cfg.Stale = nil
	cfg.Idle = "72h"
	service := fmt.Sprintf("daemon-%d", os.Getuid())
	for _, name := range []string{"junk", ".X1-lock", service} {
		must(t, os.WriteFile(filepath.Join(tmpRoot, name), []byte("x"), 0644))
	}
	must(t, os.Mkdir(tmpRoot+"/empty", 0700))
	later(71)
	if rows, e := collect(true, ""); e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
	later(73)
	cfg.Idle = ""
	if rows, e := collect(true, ""); e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
	cfg.Idle = "72h"
	expect(t, true, "QUARANTINED")
	later(74)
	expect(t, true, "DELETED")
	if exists(tmpRoot+"/junk") || !exists(tmpRoot+"/.X1-lock") || !exists(filepath.Join(tmpRoot, service)) {
		t.Fatal("wrong entry removed")
	}
}

// A copy of sleep named claude stands in for a Claude process.
func TestClaudeSessions(t *testing.T) {
	// Carry over real registrations so that running sessions stay identified.
	registered, _ := filepath.Glob(claudeHome + "/sessions/*.json")
	isolate(t)
	sleep, e := exec.LookPath("sleep")
	must(t, e)
	b, e := os.ReadFile(sleep)
	must(t, e)
	bin := filepath.Join(state, "claude")
	must(t, os.WriteFile(bin, b, 0700))
	cmd := exec.Command(bin, "60")
	must(t, cmd.Start())
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	time.Sleep(50 * time.Millisecond)
	if _, e := claudeSessions(); e == nil {
		t.Fatal("accepted unregistered process")
	}
	dir := filepath.Join(claudeHome, "sessions")
	must(t, os.Mkdir(dir, 0700))
	for _, path := range registered {
		if b, e := os.ReadFile(path); e == nil {
			must(t, os.WriteFile(filepath.Join(dir, filepath.Base(path)), b, 0600))
		}
	}
	write := func(pid int, id, start string) {
		must(t, os.WriteFile(fmt.Sprintf("%s/%d.json", dir, pid), fmt.Appendf(nil, `{"pid":%d,"sessionId":%q,"procStart":%q}`, pid, id, start), 0600))
	}
	dead := "00000000-0000-0000-0000-000000000000"
	write(cmd.Process.Pid, owner, procStart(cmd.Process.Pid))
	write(os.Getpid(), dead, "1") // Recycled PID.
	live, e := claudeSessions()
	if e != nil {
		t.Skip("other Claude processes are running:", e)
	}
	if !live[owner] || live[dead] {
		t.Fatal(live)
	}
	must(t, os.WriteFile(dir+"/bad.json", []byte("{}"), 0600))
	if _, e := claudeSessions(); e == nil {
		t.Fatal("accepted unknown record format")
	}
}
