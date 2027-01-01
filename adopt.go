package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var tmpRoot = "/tmp"
var uuid = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// liveSessions is replaced in tests.
var liveSessions = claudeSessions

func claudeTmp() string { return filepath.Join(tmpRoot, fmt.Sprintf("claude-%d", os.Getuid())) }

var claudeHome = func() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude")
}()

// scratchID mirrors how Claude Code names /tmp/claude-UID/s/ID. It is an
// internal format: if it changes, names stop matching and entries are kept.
func scratchID(session string) string {
	sum := sha256.Sum256([]byte(session))
	return fmt.Sprintf("%012d", binary.BigEndian.Uint64(sum[:8])%1_000_000_000_000)
}

func (s Session) matches(st unix.Stat_t) bool {
	return st.Ino == s.Inode && uint64(st.Dev) == s.Device
}

// locate returns the directory holding s and its name there.
func locate(parent int, s Session) (int, string, func(), error) {
	if s.Source == "" || !s.Trashed.IsZero() {
		return parent, s.name(), func() {}, nil
	}
	rel, e := filepath.Rel(tmpRoot, s.Source)
	if e != nil || !filepath.IsLocal(rel) || rel == "." {
		return 0, "", nil, errors.New("invalid source")
	}
	root, e := unix.Open(tmpRoot, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if e != nil {
		return 0, "", nil, e
	}
	if filepath.Dir(rel) == "." {
		return root, rel, func() { unix.Close(root) }, nil
	}
	defer unix.Close(root)
	dir, e := openDir(root, filepath.Dir(rel))
	if e != nil {
		return 0, "", nil, e
	}
	return dir, filepath.Base(rel), func() { unix.Close(dir) }, nil
}

func forget(id string) error {
	if e := os.Remove(filepath.Join(state, id+".json")); e != nil {
		return e
	}
	if e := os.Remove(filepath.Join(state, id+".lock")); e != nil && !os.IsNotExist(e) {
		return e
	}
	return nil
}

// claudeSessions returns the session IDs of running Claude processes. It
// fails if any cannot be identified, so callers never guess that one closed.
func claudeSessions() (map[string]bool, error) {
	type process struct {
		parent int
		claude bool
	}
	procs := map[int]process{}
	dirs, e := os.ReadDir("/proc")
	if e != nil {
		return nil, e
	}
	for _, d := range dirs {
		pid, e := strconv.Atoi(d.Name())
		if e != nil {
			continue
		}
		b, e := os.ReadFile("/proc/" + d.Name() + "/status")
		if e != nil {
			continue
		}
		field := map[string]string{}
		for _, line := range strings.Split(string(b), "\n") {
			k, v, _ := strings.Cut(line, ":")
			field[k] = strings.TrimSpace(v)
		}
		uid, _, _ := strings.Cut(field["Uid"], "\t")
		exe, _ := os.Readlink("/proc/" + d.Name() + "/exe")
		exe = strings.TrimSuffix(exe, " (deleted)")
		parent, _ := strconv.Atoi(field["PPid"])
		procs[pid] = process{parent, uid == strconv.Itoa(os.Getuid()) &&
			(field["Name"] == "claude" || filepath.Base(exe) == "claude" || strings.Contains(exe, "/claude/versions/"))}
	}
	live := map[string]bool{}
	registered := map[int]bool{}
	files, e := os.ReadDir(filepath.Join(claudeHome, "sessions"))
	if e != nil && !os.IsNotExist(e) {
		return nil, e
	}
	ns, e := os.Readlink("/proc/self/ns/pid")
	if e != nil {
		return nil, e
	}
	for _, f := range files {
		if filepath.Ext(f.Name()) != ".json" {
			continue
		}
		b, e := os.ReadFile(filepath.Join(claudeHome, "sessions", f.Name()))
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return nil, e
		}
		var r struct {
			PID       int    `json:"pid"`
			SessionID string `json:"sessionId"`
			ProcStart string `json:"procStart"`
			PIDDomain string `json:"pidDomain"`
		}
		if json.Unmarshal(b, &r) != nil || r.PID < 1 || !uuid.MatchString(r.SessionID) {
			return nil, fmt.Errorf("unrecognized Claude session record %s", f.Name())
		}
		// A PID from another namespace cannot be checked here.
		if r.PIDDomain != "" && !strings.HasSuffix(r.PIDDomain, ns) {
			live[r.SessionID] = true
			continue
		}
		if start := procStart(r.PID); start != "" && (r.ProcStart == "" || r.ProcStart == start) {
			live[r.SessionID] = true
			registered[r.PID] = true
		}
	}
	for pid, p := range procs {
		if !p.claude {
			continue
		}
		known := false
		for at, hops := pid, 0; at > 1 && hops < 128 && !known; hops++ {
			known = registered[at]
			at = procs[at].parent
		}
		if !known {
			return nil, fmt.Errorf("unregistered Claude process %d", pid)
		}
	}
	return live, nil
}

func procStart(pid int) string {
	b, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if e != nil {
		return ""
	}
	// The command name may contain spaces; fields resume after its last ")".
	fields := bytes.Fields(b[bytes.LastIndexByte(b, ')')+1:])
	if len(fields) < 20 {
		return ""
	}
	return string(fields[19])
}

// adopt refreshes records of entries not created by run and adds newly found
// ones. The grace period of a Claude entry starts when it is first seen closed.
// Records are only written when apply is set.
func adopt(ss []Session, snap func() snapshot, apply bool) ([]Session, map[string]bool, error) {
	var out []Session
	known := map[string]bool{}
	for _, s := range ss {
		if s.Source != "" && s.Trashed.IsZero() {
			var st unix.Stat_t
			e := unix.Lstat(s.Source, &st)
			if e != nil && !errors.Is(e, unix.ENOENT) && !errors.Is(e, unix.ENOTDIR) {
				return nil, nil, e
			}
			reopened := s.Owner != "" && !s.Protected && snap().live[s.Owner]
			if e != nil || !s.matches(st) || reopened {
				if apply {
					if e = forget(s.ID); e != nil {
						return nil, nil, e
					}
				}
				continue
			}
			known[s.Source] = true
		}
		out = append(out, s)
	}
	fresh := map[string]bool{}
	for _, s := range discover(snap) {
		if known[s.Source] {
			continue
		}
		if apply {
			if e := save(s); e != nil {
				return nil, nil, e
			}
		}
		fresh[s.ID] = true
		out = append(out, s)
	}
	return out, fresh, nil
}

func discover(snap func() snapshot) []Session {
	var out []Session
	add := func(path, provider, owner string) {
		var st unix.Stat_t
		if unix.Lstat(path, &st) != nil || !safe(st) {
			return
		}
		s := Session{Provider: provider, Inode: st.Ino, Device: uint64(st.Dev), Started: now(), Ended: now(), Source: path, Owner: owner}
		sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%d", path, st.Dev, st.Ino))
		s.ID = hex.EncodeToString(sum[:16])
		if owner == "" {
			// Nothing marks the end of these entries; only idle time counts.
			s.Ended = s.Ended.AddDate(-100, 0, 0)
			c := inspect(-1, s, snap())
			// An empty entry frees nothing and may be a running
			// application's private directory.
			empty := c.Files == 1 && (st.Mode&unix.S_IFMT == unix.S_IFDIR || st.Size == 0)
			if c.Decision != "QUARANTINE" || provider == "idle" && empty {
				return
			}
		}
		out = append(out, s)
	}
	for _, pattern := range cfg.Stale {
		paths, _ := filepath.Glob(filepath.Join(tmpRoot, pattern))
		for _, path := range paths {
			if path != claudeTmp() && path != base {
				add(path, "stale", "")
			}
		}
	}
	if cfg.Idle != "" {
		listed := map[string]bool{}
		for _, s := range out {
			listed[s.Source] = true
		}
		// Glob "*" matches dot files too. Those and names ending in the UID
		// belong to long-running services such as X, Wine or agent daemons.
		service := fmt.Sprintf("-%d", os.Getuid())
		paths, _ := filepath.Glob(filepath.Join(tmpRoot, "*"))
		for _, path := range paths {
			name := filepath.Base(path)
			if !listed[path] && path != base && name[0] != '.' && !strings.HasSuffix(name, service) {
				add(path, "idle", "")
			}
		}
	}
	root := claudeTmp()
	tasks, _ := filepath.Glob(filepath.Join(root, "-*", "*"))
	caches, _ := filepath.Glob(filepath.Join(root, "cache-break-state-*.json"))
	scratch, _ := filepath.Glob(filepath.Join(root, "s", "*"))
	if len(tasks)+len(caches)+len(scratch) == 0 {
		return out
	}
	// A session resumed after the process scan may look closed here. That is
	// harmless: transition scans again once the grace period has passed.
	owners := map[string]string{}
	transcripts, _ := filepath.Glob(filepath.Join(claudeHome, "projects", "*", "*.jsonl"))
	for _, path := range transcripts {
		if id := strings.TrimSuffix(filepath.Base(path), ".jsonl"); uuid.MatchString(id) {
			owners[scratchID(id)] = id
		}
	}
	p := snap()
	if p.ownersUnknown {
		return out
	}
	closed := func(path, id string) {
		if uuid.MatchString(id) && !p.live[id] {
			add(path, "claude", id)
		}
	}
	for _, path := range tasks {
		id := filepath.Base(path)
		owners[scratchID(id)] = id
		closed(path, id)
	}
	for _, path := range caches {
		closed(path, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "cache-break-state-"), ".json"))
	}
	for _, path := range scratch {
		closed(path, owners[filepath.Base(path)])
	}
	return out
}
