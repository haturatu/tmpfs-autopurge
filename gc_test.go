package main

import (
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

// isolate keeps every test away from the real /tmp and Claude sessions.
func isolate(t *testing.T) {
	t.Helper()
	oldBase, oldState, oldNow, oldCfg, oldRoot, oldHome := base, state, now, cfg, tmpRoot, claudeHome
	t.Cleanup(func() {
		base, state, now, cfg, tmpRoot, claudeHome = oldBase, oldState, oldNow, oldCfg, oldRoot, oldHome
	})
	tmpRoot, state, claudeHome = t.TempDir(), t.TempDir(), t.TempDir()
	base = filepath.Join(tmpRoot, "managed")
	must(t, os.Mkdir(base, 0700))
	cfg.AllowPartialProc = true
}
func fixture(t *testing.T) Session {
	t.Helper()
	isolate(t)
	must(t, run([]string{"sh", "-c", `test "$TMPDIR" = "$TEMP" && test "$TMPDIR" = "$CLAUDE_CODE_TMPDIR" && mkdir "$TMPDIR/nested" && echo data > "$TMPDIR/nested/f"`}))
	rows, e := records()
	must(t, e)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	return rows[0]
}
func later(hours int) {
	now = func() time.Time { return time.Now().Add(time.Duration(hours) * time.Hour) }
}
func expect(t *testing.T, apply bool, want string) {
	t.Helper()
	rows, e := collect(apply, "")
	must(t, e)
	if len(rows) != 1 || rows[0].Decision != want {
		t.Fatalf("want %s got %+v", want, rows)
	}
}
func TestLifecycle(t *testing.T) {
	s := fixture(t)
	expect(t, true, "GRACE")
	later(3)
	expect(t, false, "QUARANTINE")
	_, e := os.Stat(s.path())
	must(t, e)
	expect(t, true, "QUARANTINED")
	expect(t, true, "TRASH")
	later(4)
	expect(t, true, "DELETED")
	rows, e := records()
	must(t, e)
	if len(rows) != 0 {
		t.Fatal(rows)
	}
}
func TestRestore(t *testing.T) {
	s := fixture(t)
	later(3)
	expect(t, true, "QUARANTINED")
	must(t, change(s.ID, "restore"))
	later(5)
	expect(t, true, "PROTECTED")
	_, e := os.Stat(s.path() + "/nested/f")
	must(t, e)
}
func TestLeaseAndUnknown(t *testing.T) {
	s := fixture(t)
	later(3)
	l, e := lock(s.ID)
	must(t, e)
	expect(t, true, "LOCKED")
	l.Close()
	s.Ended = time.Time{}
	must(t, save(s))
	expect(t, true, "UNKNOWN")
}
func TestUnsafe(t *testing.T) {
	for _, kind := range []string{"keep", "hardlink", "fifo", "replacement"} {
		t.Run(kind, func(t *testing.T) {
			s := fixture(t)
			later(4)
			path := s.path()
			switch kind {
			case "keep":
				must(t, os.WriteFile(path+"/nested/.autopurge-keep", nil, 0600))
			case "hardlink":
				must(t, os.Link(path+"/nested/f", path+"/duplicate"))
			case "fifo":
				must(t, unix.Mkfifo(path+"/pipe", 0600))
			case "replacement":
				must(t, os.Rename(path, path+".old"))
				must(t, os.Mkdir(path, 0700))
			}
			rows, e := collect(true, "")
			must(t, e)
			if len(rows) != 1 || filepath.Base(rows[0].Path) != s.ID || rows[0].Decision[:7] != "BLOCKED" {
				t.Fatal(rows)
			}
			_, e = os.Stat(path)
			must(t, e)
		})
	}
}
func TestRevalidate(t *testing.T) {
	s := fixture(t)
	later(4)
	fd, e := unix.Open(base, unix.O_DIRECTORY|unix.O_RDONLY, 0)
	must(t, e)
	defer unix.Close(fd)
	cfg.AllowPartialProc = false
	if inspect(fd, s, snapshot{incomplete: true}).Decision != "INCOMPLETE_PROC" {
		t.Fatal("missing proc guard")
	}
	p := snapshot{busy: map[string]bool{}}
	p.observe(s.path() + "/nested/f")
	if inspect(fd, s, p).Decision != "IN_USE" {
		t.Fatal("missing busy guard")
	}
	cfg.AllowPartialProc = true
	c := inspect(fd, s, snapshot{})
	must(t, os.WriteFile(s.path()+"/new", nil, 0600))
	if transition(fd, c) == nil {
		t.Fatal("accepted changed tree")
	}
}
