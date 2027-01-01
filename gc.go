package main

import (
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"math"
	"os"
	"sort"
	"strings"
	"time"
)

type Config struct {
	Apply            bool   `toml:"apply"`
	AllowPartialProc bool   `toml:"allow_partial_proc"`
	Grace            string `toml:"grace"`
	Quarantine       string `toml:"quarantine"`
	High             int    `toml:"high"`
	Target           int    `toml:"target"`
}

var cfg = Config{
	Apply:      true,
	Grace:      "2h",
	Quarantine: "15m",
	High:       70,
	Target:     55,
}

type Candidate struct {
	ID, Provider, Path, Decision string
	Bytes, Files                 int64
	Activity                     time.Time
	Score                        float64
}

func usage() (int, error) {
	var s unix.Statfs_t
	if e := unix.Statfs(base, &s); e != nil {
		return 0, e
	}
	if s.Blocks == 0 {
		return 0, errors.New("unknown filesystem capacity")
	}
	return int(100 * (s.Blocks - s.Bavail) / s.Blocks), nil
}
func openDir(fd int, name string) (int, error) {
	return unix.Openat2(fd, name, &unix.OpenHow{Flags: unix.O_DIRECTORY | unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOATIME, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
}
func safe(st unix.Stat_t) bool {
	return st.Uid == uint32(os.Getuid()) && (st.Mode&unix.S_IFMT == unix.S_IFDIR || st.Mode&unix.S_IFMT == unix.S_IFREG && st.Nlink == 1)
}

// removable also admits symlinks: they are unlinked, never followed.
func removable(st unix.Stat_t) bool {
	return safe(st) || st.Uid == uint32(os.Getuid()) && st.Mode&unix.S_IFMT == unix.S_IFLNK
}
func (c *Candidate) account(st unix.Stat_t) {
	c.Bytes += st.Blocks * 512
	c.Files++
	for _, ts := range []unix.Timespec{st.Mtim, st.Ctim, st.Atim} {
		t := time.Unix(ts.Unix())
		if t.After(c.Activity) {
			c.Activity = t
		}
	}
}

// walk owns fd. Never follow a symlink or cross a mount, even during removal.
func walk(fd int, c *Candidate, remove bool, depth int) error {
	f := os.NewFile(uintptr(fd), "session")
	defer f.Close()
	if depth > 128 {
		return errors.New("too deep")
	}
	names, e := f.Readdirnames(-1)
	if e != nil {
		return e
	}
	for _, name := range names {
		if name == ".autopurge-keep" {
			return errors.New("keep marker")
		}
		var st unix.Stat_t
		if e = unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); e != nil {
			return e
		}
		if !removable(st) {
			return errors.New("unsafe entry")
		}
		c.account(st)
		flags := 0
		if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			child, e := openDir(fd, name)
			if e != nil {
				return e
			}
			var actual unix.Stat_t
			if unix.Fstat(child, &actual) != nil || actual.Dev != st.Dev || actual.Ino != st.Ino {
				unix.Close(child)
				return errors.New("directory changed")
			}
			if e = walk(child, c, remove, depth+1); e != nil {
				return e
			}
			flags = unix.AT_REMOVEDIR
		}
		if remove {
			var current unix.Stat_t
			if unix.Fstatat(fd, name, &current, unix.AT_SYMLINK_NOFOLLOW) != nil || current.Ino != st.Ino || current.Dev != st.Dev || !removable(current) || flags == 0 && current.Ctim != st.Ctim {
				return errors.New("entry changed")
			}
			if e = unix.Unlinkat(fd, name, flags); e != nil {
				return e
			}
		}
	}
	return nil
}
func tree(parent int, s Session, c *Candidate, remove bool) error {
	fd, e := openDir(parent, s.name())
	if e != nil {
		return e
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Ino != s.Inode || uint64(st.Dev) != s.Device || !safe(st) || st.Mode&0777 != 0700 {
		unix.Close(fd)
		return errors.New("identity changed")
	}
	c.account(st)
	return walk(fd, c, remove, 0)
}
func inspect(parent int, s Session, p snapshot) Candidate {
	c := Candidate{ID: s.ID, Provider: s.Provider, Path: s.path(), Decision: "PROTECTED"}
	if e := tree(parent, s, &c, false); e != nil {
		c.Decision = "BLOCKED: " + e.Error()
		return c
	}
	grace, _ := time.ParseDuration(cfg.Grace)
	retention, _ := time.ParseDuration(cfg.Quarantine)
	switch {
	case s.Protected:
	case s.Ended.IsZero():
		c.Decision = "UNKNOWN"
	case p.busy[s.name()]:
		c.Decision = "IN_USE"
	case p.incomplete && !cfg.AllowPartialProc:
		c.Decision = "INCOMPLETE_PROC"
	case !s.Trashed.IsZero():
		c.Decision = "TRASH"
		if now().Sub(s.Trashed) >= retention && !c.Activity.After(s.Trashed) {
			c.Decision = "DELETE"
		}
	case now().Sub(s.Ended) < grace || now().Sub(c.Activity) < grace:
		c.Decision = "GRACE"
	default:
		c.Decision = "QUARANTINE"
	}
	c.Score = 0.4*min(now().Sub(c.Activity).Hours()/72, 1) + 0.3*min(math.Log2(1+float64(c.Bytes)/(1<<20))/12, 1) + 0.2 + 0.1*min(math.Log2(1+float64(c.Files))/14, 1)
	return c
}
func collect(apply bool, filter string) ([]Candidate, error) {
	l, e := lock("gc")
	if e != nil {
		return nil, e
	}
	defer l.Close()
	parent, e := unix.Open(base, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if e != nil {
		return nil, e
	}
	defer unix.Close(parent)
	ss, e := records()
	if e != nil {
		return nil, e
	}
	var out []Candidate
	var p snapshot
	checked := false
	for _, s := range ss {
		if filter != "" && filter != s.Provider {
			continue
		}
		lease, e := lock(s.ID)
		if e != nil {
			out = append(out, Candidate{ID: s.ID, Provider: s.Provider, Path: s.path(), Decision: "LOCKED"})
			continue
		}
		if !checked && !s.Ended.IsZero() && !s.Protected {
			p = processes()
			checked = true
		}
		c := inspect(parent, s, p)
		lease.Close()
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if !apply {
		return out, nil
	}
	for i, c := range out {
		if c.Decision != "DELETE" && c.Decision != "QUARANTINE" {
			continue
		}
		if e = transition(parent, c); e != nil {
			return out, e
		}
		out[i].Decision += "D"
	}
	return out, nil
}
func transition(parent int, c Candidate) error {
	lease, e := lock(c.ID)
	if e != nil {
		return e
	}
	defer lease.Close()
	s, e := load(c.ID)
	if e != nil {
		return e
	}
	fresh := inspect(parent, s, processes())
	if fresh.Decision != c.Decision || !fresh.Activity.Equal(c.Activity) || fresh.Bytes != c.Bytes || fresh.Files != c.Files {
		return errors.New("candidate changed")
	}
	switch c.Decision {
	case "QUARANTINE":
		if e = unix.Renameat2(parent, s.ID, parent, ".trash-"+s.ID, unix.RENAME_NOREPLACE); e != nil {
			return e
		}
		s.Trashed = now()
		return save(s)
	case "DELETE":
		if e = tree(parent, s, &Candidate{}, true); e != nil {
			return e
		}
		if e = unix.Unlinkat(parent, s.name(), unix.AT_REMOVEDIR); e != nil {
			return e
		}
		if e = os.Remove(state + "/" + s.ID + ".json"); e != nil {
			return e
		}
		return os.Remove(state + "/" + s.ID + ".lock")
	}
	return errors.New("invalid transition")
}
func change(id, action string) error {
	g, e := lock("gc")
	if e != nil {
		return e
	}
	defer g.Close()
	s, e := load(id)
	if e != nil {
		return e
	}
	l, e := lock(id)
	if e != nil {
		return e
	}
	defer l.Close()
	switch action {
	case "protect":
		s.Protected = true
	case "unprotect":
		s.Protected = false
	case "restore":
		if s.Trashed.IsZero() {
			return errors.New("not quarantined")
		}
		if e = unix.Renameat2(unix.AT_FDCWD, s.path(), unix.AT_FDCWD, base+"/"+id, unix.RENAME_NOREPLACE); e != nil {
			return e
		}
		s.Trashed = time.Time{}
		s.Protected = true
	default:
		return fmt.Errorf("unknown action %s", strings.TrimSpace(action))
	}
	return save(s)
}
