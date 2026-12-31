package main

import (
	"github.com/spf13/cobra"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionCompletion(t *testing.T) {
	old := state
	t.Cleanup(func() { state = old })
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", home)
	state = filepath.Join(home, "tmpfs-autopurge")
	must(t, os.Mkdir(state, 0700))
	active := strings.Repeat("a", 32)
	trash := strings.Repeat("b", 32)
	must(t, save(Session{ID: active}))
	must(t, save(Session{ID: trash, Trashed: time.Now()}))
	for _, tc := range []struct{ name, prefix, want string }{{"restore", "", trash}, {"protect", "a", active}, {"explain", "c", ""}} {
		got, _ := completeSession(&cobra.Command{Use: tc.name}, nil, tc.prefix)
		if strings.Join(got, ",") != tc.want {
			t.Fatal(tc, got)
		}
	}
}
