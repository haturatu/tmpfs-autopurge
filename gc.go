package main

import (
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type Config struct {
	Apply            bool `toml:"apply"`
	AllowPartialProc bool `toml:"allow_partial_proc"`
	// IgnoreProc names processes (as in /proc/PID/comm) that may be unreadable.
	IgnoreProc []string `toml:"ignore_proc"`
	Grace      string   `toml:"grace"`
	Quarantine string   `toml:"quarantine"`
	High       int      `toml:"high"`
	Target     int      `toml:"target"`
	// Stale lists top-level /tmp names collected once idle for StaleGrace.
	Stale      []string `toml:"stale"`
	StaleGrace string   `toml:"stale_grace"`
	// Idle collects any other top-level /tmp entry unused this long. Empty
	// disables it.
	Idle string `toml:"idle"`
}

var cfg = Config{
	Apply:      true,
	IgnoreProc: []string{"kwin_wayland", "polkit-kde-auth"},
	Grace:      "2h",
	Quarantine: "15m",
	High:       70,
	Target:     55,
	Stale:      []string{".bun-*.so", ".bun-*.node", "codex-clipboard-*.png", "node-compile-cache", "uv-*.lock", "org.chromium.Chromium.chromium_chrome_url_fetcher_.*"},
	StaleGrace: "24h",
	Idle:       "240h",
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
	dir, name, done, e := locate(parent, s)
	if e != nil {
		return e
	}
	defer done()
	var st unix.Stat_t
	if e = unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW); e != nil {
		return e
	}
	// Adopted entries keep the mode chosen by their creator.
	mode := st.Mode&0777 == 0700 || s.Source != "" && st.Mode&0022 == 0
	if !s.matches(st) || !safe(st) || !mode {
		return errors.New("identity changed")
	}
	c.account(st)
	if st.Mode&unix.S_IFMT == unix.S_IFREG {
		if remove {
			return unix.Unlinkat(dir, name, 0)
		}
		return nil
	}
	fd, e := openDir(dir, name)
	if e != nil {
		return e
	}
	var actual unix.Stat_t
	if unix.Fstat(fd, &actual) != nil || !s.matches(actual) {
		unix.Close(fd)
		return errors.New("identity changed")
	}
	if e = walk(fd, c, remove, 0); e != nil || !remove {
		return e
	}
	return unix.Unlinkat(dir, name, unix.AT_REMOVEDIR)
}
func inspect(parent int, s Session, p snapshot) Candidate {
	c := Candidate{ID: s.ID, Provider: s.Provider, Path: s.path(), Decision: "PROTECTED"}
	if e := tree(parent, s, &c, false); e != nil {
		c.Decision = "BLOCKED: " + e.Error()
		return c
	}
	grace, _ := time.ParseDuration(cfg.Grace)
	if s.Source != "" && s.Owner == "" {
		grace, _ = time.ParseDuration(cfg.StaleGrace)
		if s.Provider == "idle" {
			d, e := time.ParseDuration(cfg.Idle)
			if e != nil {
				c.Decision = "UNKNOWN" // Disabled after this entry was recorded.
				return c
			}
			grace = d
		}
	}
	retention, _ := time.ParseDuration(cfg.Quarantine)
	switch {
	case s.Protected:
	case s.Ended.IsZero():
		c.Decision = "UNKNOWN"
	case s.Owner != "" && p.ownersUnknown:
		c.Decision = "UNKNOWN"
	case s.Owner != "" && p.live[s.Owner], p.uses(s):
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
	snap := sync.OnceValue(processes)
	ss, fresh, e := adopt(ss, snap, apply)
	if e != nil {
		return nil, e
	}
	for _, s := range ss {
		if filter != "" && filter != s.Provider {
			continue
		}
		if fresh[s.ID] && !apply {
			// A preview must not leave lock files behind.
			out = append(out, inspect(parent, s, snap()))
			continue
		}
		lease, e := lock(s.ID)
		if e != nil {
			out = append(out, Candidate{ID: s.ID, Provider: s.Provider, Path: s.path(), Decision: "LOCKED"})
			continue
		}
		var p snapshot
		if !s.Ended.IsZero() && !s.Protected {
			p = snap()
		}
		c := inspect(parent, s, p)
		lease.Close()
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if !apply {
		return out, nil
	}
	var failed []error
	for i, c := range out {
		if c.Decision != "DELETE" && c.Decision != "QUARANTINE" {
			continue
		}
		if e = transition(parent, c); e != nil {
			// One busy entry must not stop the others from being collected.
			out[i].Decision = "BLOCKED: " + e.Error()
			failed = append(failed, fmt.Errorf("%s: %w", c.Path, e))
			continue
		}
		out[i].Decision += "D"
	}
	return out, errors.Join(failed...)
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
		dir, name, done, e := locate(parent, s)
		if e != nil {
			return e
		}
		defer done()
		if e = unix.Renameat2(dir, name, parent, ".trash-"+s.ID, unix.RENAME_NOREPLACE); e != nil {
			return e
		}
		s.Trashed = now()
		return save(s)
	case "DELETE":
		if e = tree(parent, s, &Candidate{}, true); e != nil {
			return e
		}
		return forget(s.ID)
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
		target := s.Source
		if target == "" {
			target = base + "/" + id
		}
		if e = unix.Renameat2(unix.AT_FDCWD, s.path(), unix.AT_FDCWD, target, unix.RENAME_NOREPLACE); e != nil {
			return e
		}
		s.Trashed = time.Time{}
		s.Protected = true
	default:
		return fmt.Errorf("unknown action %s", strings.TrimSpace(action))
	}
	return save(s)
}
