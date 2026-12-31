package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/pelletier/go-toml/v2"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var configPath string

func initPaths() error {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		return errors.New("run as an unprivileged user")
	}
	dir, e := stateHome()
	if e != nil {
		return e
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	state = filepath.Join(dir, "tmpfs-autopurge")
	if e = private(state); e != nil {
		return e
	}
	if e = private(base); e != nil {
		return e
	}
	conf, e := os.UserConfigDir()
	if e != nil {
		return e
	}
	configPath = filepath.Join(conf, "tmpfs-autopurge/config.toml")
	b, e := os.ReadFile(configPath)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	if e = toml.NewDecoder(bytes.NewReader(b)).DisallowUnknownFields().Decode(&cfg); e != nil {
		return e
	}
	for _, v := range []string{cfg.Grace, cfg.Quarantine} {
		if d, e := time.ParseDuration(v); e != nil || d < time.Minute {
			return errors.New("durations must be at least 1m")
		}
	}
	if cfg.Target < 1 || cfg.High > 100 || cfg.Target >= cfg.High {
		return errors.New("expected 0 < target < high <= 100")
	}
	return nil
}
func daemon(ctx context.Context) error {
	l, e := lock("daemon")
	if e != nil {
		return fmt.Errorf("daemon lock: %w", e)
	}
	defer l.Close()
	fmt.Printf("INFO daemon started apply=%t\n", cfg.Apply)
	var high bool
	var next time.Time
	for {
		used, e := usage()
		if e != nil {
			return e
		}
		high = used >= cfg.High || high && used > cfg.Target
		delay := 30 * time.Second
		if used >= 85 {
			delay = 10 * time.Second
		}
		if high || !now().Before(next) {
			rows, e := collect(cfg.Apply, "")
			if e != nil {
				fmt.Fprintln(os.Stderr, "WARN", e)
			} else {
				for _, c := range rows {
					fmt.Printf("INFO %s %s %d\n", c.ID, c.Decision, c.Bytes)
				}
			}
			next = now().Add(5 * time.Minute)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
}
func inventory() ([]Candidate, error) {
	root, e := unix.Open("/tmp", unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if e != nil {
		return nil, e
	}
	defer unix.Close(root)
	entries, e := os.ReadDir("/tmp")
	if e != nil {
		return nil, e
	}
	var rows []Candidate
	for _, entry := range entries {
		name := entry.Name()
		if name == filepath.Base(base) {
			continue
		}
		var st unix.Stat_t
		if unix.Fstatat(root, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || !safe(st) {
			continue
		}
		c := Candidate{Path: "/tmp/" + name, Provider: "generic", Decision: "UNMANAGED"}
		for _, provider := range []string{"claude", "codex", "opencode"} {
			if strings.HasPrefix(name, provider+"-") {
				c.Provider = provider
				c.Decision = "UNKNOWN"
			}
		}
		c.account(st)
		if name == fmt.Sprintf("claude-%d", os.Getuid()) && entry.IsDir() {
			if scratch := scratchpads(root, name); len(scratch) > 0 {
				rows = append(rows, scratch...)
				continue
			}
		}
		if entry.IsDir() {
			fd, e := openDir(root, name)
			if e != nil || walk(fd, &c, false, 0) != nil {
				c.Decision = "UNMANAGED_PARTIAL"
			}
		}
		rows = append(rows, c)
	}
	return rows, nil
}

// These unmanaged scratchpads are visible only to scan --all. They never
// enter the persisted session registry used by collect.
func scratchpads(root int, name string) []Candidate {
	dir := name + "/s"
	fd, e := openDir(root, dir)
	if e != nil {
		return nil
	}
	f := os.NewFile(uintptr(fd), dir)
	defer f.Close()
	ids, e := f.Readdirnames(-1)
	if e != nil {
		return nil
	}
	var rows []Candidate
	for _, id := range ids {
		rel := id + "/scratchpad"
		child, e := openDir(fd, rel)
		if e != nil {
			continue
		}
		c := Candidate{Path: "/tmp/" + dir + "/" + rel, Provider: "claude", Decision: "UNKNOWN"}
		if walk(child, &c, false, 0) != nil {
			c.Decision = "UNMANAGED_PARTIAL"
		}
		rows = append(rows, c)
	}
	return rows
}

func stateHome() (string, error) {
	home, e := os.UserHomeDir()
	if e != nil {
		return "", e
	}
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		dir = filepath.Join(home, ".local/state")
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("expected absolute XDG_STATE_HOME")
	}
	return dir, nil
}
