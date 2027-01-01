package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pelletier/go-toml/v2"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

func cli() *cobra.Command {
	var jsonOut, apply, dry, all bool
	var provider string
	root := &cobra.Command{Use: "tmpfs-autopurge", Short: "Collect completed Linux temporary sessions", SilenceErrors: true, SilenceUsage: true, PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
		if cmd.Name() == cobra.ShellCompRequestCmd || cmd.Name() == cobra.ShellCompNoDescRequestCmd || cmd.Parent().Name() == "completion" {
			return nil
		}
		return initPaths()
	}}
	root.PersistentFlags().BoolVar(&jsonOut, "json", false, "print scan or status as JSON")
	add := func(parent *cobra.Command, use, desc string, args cobra.PositionalArgs, fn func(*cobra.Command, []string) error) {
		cmd := &cobra.Command{Use: use, Short: desc, Args: args, RunE: fn}
		switch cmd.Name() {
		case "explain", "restore", "protect", "unprotect":
			cmd.ValidArgsFunction = completeSession
		case "run":
			cmd.ValidArgsFunction = completeAgent
		}
		parent.AddCommand(cmd)
	}
	add(root, "run -- COMMAND [ARG...]", "Run in a private temporary session", cobra.MinimumNArgs(1), func(_ *cobra.Command, a []string) error { return run(a) })
	add(root, "daemon", "Monitor capacity in the foreground", cobra.NoArgs, func(c *cobra.Command, _ []string) error {
		ctx, cancel := signal.NotifyContext(c.Context(), syscall.SIGTERM, os.Interrupt)
		defer cancel()
		return daemon(ctx)
	})
	add(root, "status", "Show usage and daemon state", cobra.NoArgs, func(_ *cobra.Command, _ []string) error {
		used, e := usage()
		if e != nil {
			return e
		}
		f, e := lock("daemon")
		running := errors.Is(e, unix.EWOULDBLOCK)
		if e == nil {
			f.Close()
		} else if !running {
			return e
		}
		if jsonOut {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"used_percent": used, "daemon": running, "configured_apply": cfg.Apply})
		}
		fmt.Printf("/tmp %d%% used  daemon=%t  configured_apply=%t\n", used, running, cfg.Apply)
		return nil
	})
	list := func(c *cobra.Command, a []string) error {
		rows, e := collect(c.Name() == "purge" && apply, provider)
		if e != nil {
			return e
		}
		if all {
			extra, e := inventory()
			if e != nil {
				return e
			}
			managed := len(rows)
			for _, x := range extra {
				if !slices.ContainsFunc(rows[:managed], func(r Candidate) bool {
					return x.Path == r.Path || strings.HasPrefix(x.Path, r.Path+"/")
				}) {
					rows = append(rows, x)
				}
			}
		}
		result := []Candidate{}
		for _, r := range rows {
			if len(a) > 0 && a[0] != r.ID && a[0] != r.Path {
				continue
			}
			if c.Parent().Name() == "trash" && !strings.HasPrefix(filepath.Base(r.Path), ".trash-") {
				continue
			}
			result = append(result, r)
		}
		if len(a) > 0 && len(result) == 0 {
			return errors.New("session not found")
		}
		if jsonOut {
			return json.NewEncoder(os.Stdout).Encode(result)
		}
		for _, r := range result {
			fmt.Printf("%-20s %12d %s %q %q\n", r.Decision, r.Bytes, r.ID, r.Provider, r.Path)
		}
		return nil
	}
	scan := &cobra.Command{Use: "scan", Short: "Preview collection", Args: cobra.NoArgs, RunE: list}
	scan.Flags().BoolVar(&all, "all", false, "also inspect unmanaged /tmp entries")
	purge := &cobra.Command{Use: "purge", Short: "Preview or apply one collection pass", Args: cobra.NoArgs, RunE: list}
	purge.Flags().BoolVar(&apply, "apply", false, "execute eligible transitions")
	purge.Flags().BoolVar(&dry, "dry-run", false, "preview only (default)")
	purge.MarkFlagsMutuallyExclusive("apply", "dry-run")
	purge.Flags().StringVar(&provider, "provider", "", "filter by executable name")
	purge.RegisterFlagCompletionFunc("provider", completeAgent)
	root.AddCommand(scan, purge)
	add(root, "explain ID|PATH", "Show a managed session decision", cobra.ExactArgs(1), list)
	trash := &cobra.Command{Use: "trash", Short: "Inspect and restore quarantine"}
	sessions := &cobra.Command{Use: "sessions", Short: "Inspect managed sessions"}
	root.AddCommand(trash, sessions)
	for _, parent := range []*cobra.Command{sessions, trash} {
		add(parent, "list", "List session decisions", cobra.NoArgs, list)
	}
	for _, name := range []string{"protect", "unprotect", "restore"} {
		parent := root
		if name == "restore" {
			parent = trash
		}
		add(parent, name+" ID", name+" a managed session", cobra.ExactArgs(1), func(c *cobra.Command, a []string) error { return change(a[0], c.Name()) })
	}
	conf := &cobra.Command{Use: "config", Short: "Manage TOML settings"}
	root.AddCommand(conf)
	add(conf, "show", "Show effective configuration", cobra.NoArgs, func(*cobra.Command, []string) error { return toml.NewEncoder(os.Stdout).Encode(cfg) })
	add(conf, "init", "Create configuration", cobra.NoArgs, func(*cobra.Command, []string) error {
		if e := os.MkdirAll(filepath.Dir(configPath), 0700); e != nil {
			return e
		}
		f, e := os.OpenFile(configPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		defer f.Close()
		fmt.Println(configPath)
		return toml.NewEncoder(f).Encode(cfg)
	})
	return root
}
func main() {
	if e := cli().Execute(); e != nil {
		var exit *exec.ExitError
		if errors.As(e, &exit) && exit.ExitCode() > 0 {
			os.Exit(exit.ExitCode())
		}
		fmt.Fprintln(os.Stderr, "ERROR", e)
		os.Exit(1)
	}
}
