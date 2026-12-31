package main

import (
	"bufio"
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type snapshot struct {
	busy       map[string]bool
	incomplete bool
}

func (p *snapshot) observe(path string) {
	rel, ok := strings.CutPrefix(path, base+"/")
	if !ok {
		return
	}
	name, _, _ := strings.Cut(rel, "/")
	p.busy[name] = true
}
func processes() snapshot {
	p := snapshot{busy: map[string]bool{}}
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
		check := func(err error) {
			if err != nil && !os.IsNotExist(err) && !errors.Is(err, unix.ESRCH) {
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
			if k == "TMPDIR" || k == "TMP" || k == "TEMP" {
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
			if i := strings.Index(line, base+"/"); i >= 0 {
				p.observe(line[i:])
			}
		}
		check(sc.Err())
		f.Close()
	}
	return p
}
