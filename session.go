package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type Session struct {
	ID, Provider            string
	Inode, Device           uint64
	Started, Ended, Trashed time.Time
	Protected               bool
	// Source is set for entries not created by run. Owner is the Claude
	// session ID that must stay closed until the entry is deleted.
	Source, Owner string `json:",omitempty"`
}

var base = fmt.Sprintf("/tmp/tmpfs-autopurge-%d", os.Getuid())
var state string
var now = time.Now

func private(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	var s unix.Stat_t
	if err := unix.Lstat(path, &s); err != nil {
		return err
	}
	if s.Uid != uint32(os.Getuid()) || s.Mode&(unix.S_IFMT|0777) != unix.S_IFDIR|0700 {
		return fmt.Errorf("unsafe directory %s", path)
	}
	return nil
}

func lock(name string) (*os.File, error) {
	f, e := os.OpenFile(filepath.Join(state, name+".lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, e
	}
	if e = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); e != nil {
		f.Close()
		return nil, e
	}
	return f, nil
}

func valid(id string) bool { _, e := hex.DecodeString(id); return len(id) == 32 && e == nil }
func load(id string) (s Session, err error) {
	if !valid(id) {
		return s, errors.New("invalid session ID")
	}
	b, e := os.ReadFile(filepath.Join(state, id+".json"))
	if e != nil {
		return s, e
	}
	if json.Unmarshal(b, &s) != nil || s.ID != id {
		return s, errors.New("invalid session record")
	}
	return s, nil
}
func save(s Session) error {
	b, e := json.Marshal(s)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(state, ".new-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(b)
	if err := f.Close(); err != nil {
		return err
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), filepath.Join(state, s.ID+".json"))
}

func (s Session) name() string {
	if !s.Trashed.IsZero() {
		return ".trash-" + s.ID
	}
	return s.ID
}
func (s Session) path() string {
	if s.Source != "" && s.Trashed.IsZero() {
		return s.Source
	}
	return filepath.Join(base, s.name())
}

func run(args []string) error {
	id := make([]byte, 16)
	if _, e := rand.Read(id); e != nil {
		return e
	}
	s := Session{ID: hex.EncodeToString(id), Provider: filepath.Base(args[0]), Started: now()}
	l, e := lock(s.ID)
	if e != nil {
		return e
	}
	defer l.Close()
	if e = os.Mkdir(s.path(), 0700); e != nil {
		return e
	}
	var st unix.Stat_t
	if e = unix.Lstat(s.path(), &st); e != nil {
		return e
	}
	s.Inode = st.Ino
	s.Device = uint64(st.Dev)
	if e = save(s); e != nil {
		return e
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "TMPDIR="+s.path(), "TEMP="+s.path(), "TMP="+s.path(), "CLAUDE_CODE_TMPDIR="+s.path())
	// Inherited descriptors keep the lease alive for cooperating descendants.
	cmd.ExtraFiles = []*os.File{l}
	result := cmd.Run()
	s.Ended = now()
	if e = save(s); e != nil {
		return e
	}
	return result
}

func records() ([]Session, error) {
	entries, e := os.ReadDir(state)
	if e != nil {
		return nil, e
	}
	var out []Session
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !valid(id) {
			continue
		}
		s, e := load(id)
		if e != nil {
			return nil, e
		}
		out = append(out, s)
	}
	return out, nil
}
