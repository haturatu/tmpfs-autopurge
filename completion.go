package main

import (
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

func completeAgent(_ *cobra.Command, args []string, prefix string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveDefault
	}
	var out []string
	for _, name := range []string{"claude", "codex", "opencode"} {
		if strings.HasPrefix(name, prefix) {
			out = append(out, name)
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// Only read the session registry. Tab completion must not scan /tmp or /proc.
func completeSession(cmd *cobra.Command, args []string, prefix string) ([]string, cobra.ShellCompDirective) {
	dir, e := stateHome()
	if len(args) > 0 || e != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	state = filepath.Join(dir, "tmpfs-autopurge")
	sessions, e := records()
	if e != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for _, s := range sessions {
		if cmd.Name() == "restore" && s.Trashed.IsZero() {
			continue
		}
		if strings.HasPrefix(s.ID, prefix) {
			out = append(out, s.ID)
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}
