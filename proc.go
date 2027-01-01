package main

import (
	"bufio"
	"bytes"
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type snapshot struct {
	busy       map[string]bool
	incomplete bool
	// paths holds every referenced path below tmpRoot.
	paths map[string]bool
	// live holds Claude session IDs owned by running processes. When
	// ownersUnknown is set, no session may be considered closed.
	live          map[string]bool
	ownersUnknown bool
}

func (p *snapshot) observe(path string) {
	if p.paths != nil && strings.HasPrefix(path, tmpRoot+"/") {
		p.paths[strings.TrimSuffix(path, " (deleted)")] = true
	}
	rel, ok := strings.CutPrefix(path, base+"/")
	if !ok {
		return
	}
	name, _, _ := strings.Cut(rel, "/")
	p.busy[name] = true
}
func (p snapshot) uses(s Session) bool {
	if s.Source == "" || !s.Trashed.IsZero() {
		return p.busy[s.name()]
	}
	for path := range p.paths {
		if path == s.Source || strings.HasPrefix(path, s.Source+"/") {
			return true
		}
	}
	return false
}
func processes() snapshot {
	p := snapshot{busy: map[string]bool{}, paths: map[string]bool{}}
	live, e := liveSessions()
	p.live, p.ownersUnknown = live, e != nil
	dirs, e := os.ReadDir("/proc")
	if e != nil || len(dirs) == 0 {
		p.incomplete = true
		return p
	}
	for _, d := range dirs {
		pid, e := strconv.Atoi(d.Name())
		if e != nil || pid == os.Getpid() {
			continue
		}
		root := filepath.Join("/proc", d.Name())
		var st unix.Stat_t
		if unix.Stat(root, &st) != nil || st.Uid != uint32(os.Getuid()) {
			continue
		}
		// A zombie has already released its files but still denies some reads.
		if stat, e := os.ReadFile(root + "/stat"); e == nil && bytes.HasPrefix(stat[bytes.LastIndexByte(stat, ')')+1:], []byte(" Z")) {
			continue
		}
		comm, _ := os.ReadFile(root + "/comm")
		ignored := slices.Contains(cfg.IgnoreProc, strings.TrimSpace(string(comm)))
		check := func(err error) {
			if err != nil && !ignored && !os.IsNotExist(err) && !errors.Is(err, unix.ESRCH) {
				p.incomplete = true
			}
		}
		link := func(path string) { v, e := os.Readlink(path); check(e); p.observe(v) }
		link(root + "/cwd")
		link(root + "/exe")
		files, e := os.ReadDir(root + "/fd")
		check(e)
		for _, f := range files {
			link(root + "/fd/" + f.Name())
		}
		b, e := os.ReadFile(root + "/environ")
		check(e)
		for _, pair := range strings.Split(string(b), "\x00") {
			k, v, _ := strings.Cut(pair, "=")
			if k == "TMPDIR" || k == "TMP" || k == "TEMP" || k == "CLAUDE_CODE_TMPDIR" {
				p.observe(v)
			}
		}
		f, e := os.Open(root + "/maps")
		check(e)
		if e != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := sc.Text()
			if i := strings.Index(line, tmpRoot+"/"); i >= 0 {
				p.observe(line[i:])
			}
		}
		check(sc.Err())
		f.Close()
	}
	return p
}
