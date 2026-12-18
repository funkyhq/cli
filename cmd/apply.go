package cmd

import (
	"bufio"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/funkyhq/cli/internal/apply"
)

func newApplyCmd() *cobra.Command {
	return applyCommand(func(stream any) bool {
		f, ok := stream.(*os.File)
		return ok && term.IsTerminal(int(f.Fd()))
	})
}

func applyCommand(isTerminal func(any) bool) *cobra.Command {
	var dryRun, yes, verbose bool
	var opts apply.Options
	var lockFile string
	c := &cobra.Command{
		Use:   "apply [path ...]",
		Short: "Preview and apply agent files and skills to the selected project",
		Long: `Pass agent YAML files, skill folders or directories relative to where you
run the command. Use . to search the current directory recursively. Scans
and globs skip hidden directories unless you name them explicitly.

Funky looks for the nearest funky-lock.json up to the Git root. Run the
first apply from the project root. Without paths, apply follows the lockfile
and any skills referenced by the tracked agents. At a terminal, Funky also
offers to include untracked resources. Use --dry-run . or --yes . to include
new resources without a discovery prompt.

At confirmation, type d to toggle details or y to apply. Use --verbose for
unchanged resources and full values. Dry runs and unattended plans show
field changes automatically, including prompt text.

A skill is a folder containing SKILL.md. In an agent's skills list, use
paths or globs relative to that agent. A bare name still means skills/<name>.

Each new path creates a separate resource, even when names match. Commit
funky-lock.json to share the saved IDs with collaborators and CI. Use one
lockfile per project. Moving a file creates a new resource. Missing files
leave the original resources in Cloud unless you pass --prune.

Agent updates replace the entire configuration. Review the plan for cleared
fields. If Cloud already matches, apply only refreshes the saved version.
Conflicting external edits block apply until reviewed with --force.`,
		Example: `  # agents/reviewer.yaml
  harness: codex
  model: gpt-6.2-sol
  system_prompt: |
    Review changes for regressions. Include file paths and line numbers.
  network:
    type: limited
    allowed_hosts: [github.com]

  funky apply --dry-run .
  funky apply agents/reviewer.yaml
  funky apply agents/ .claude/skills/
  funky apply --yes .`,
		RunE: func(cmd *cobra.Command, args []string) error {
			root, prefix, lockPath := ".", ".", lockFile
			if !cmd.Flags().Changed("lock-file") {
				var err error
				root, prefix, err = findApplyRoot()
				if err != nil {
					return err
				}
				lockPath = filepath.Join(root, apply.DefaultLockFile)
			}
			lock, err := apply.ReadLock(lockPath)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			interactive := !yes && !dryRun && isTerminal(cmd.InOrStdin()) && isTerminal(out)
			ui := applyUI{in: bufio.NewReader(cmd.InOrStdin()), out: out, verbose: verbose}
			if len(args) == 0 && len(lock.Resources) == 0 && !interactive {
				fmt.Fprintln(out, "No tracked resources. Pass . to include new files.")
				return nil
			}
			// Convert caller-relative arguments to project-relative lock keys.
			if prefix != "." {
				for i, arg := range args {
					if arg == "" || strings.HasPrefix(filepath.ToSlash(arg), "/") || filepath.VolumeName(arg) != "" {
						return fmt.Errorf("invalid project path %q: use a relative path inside the project", arg)
					}
					args[i] = filepath.Join(prefix, arg)
				}
			}
			files, err := lock.LoadFiles(root, args)
			if err != nil {
				return err
			}
			if len(args) == 0 && interactive {
				candidates, err := files.Untracked(root)
				if err != nil {
					return err
				}
				if len(candidates) > 0 && ui.includeNew(root, candidates) {
					files, err = lock.LoadFiles(root, nil, candidates...)
					if err != nil {
						return err
					}
				}
			}
			if len(files.Agents)+len(files.Skills)+len(files.Missing) == 0 {
				fmt.Fprintln(out, "No agent files or skill folders.")
				return nil
			}
			client, target, origin, err := newClient(cmd.Context())
			if err != nil {
				return err
			}
			if err := lock.Bind(origin); err != nil {
				return err
			}
			plan, err := apply.Build(cmd.Context(), client, lock, files, opts)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Plan for %s (%s):\n", target, lockPath)
			if len(lock.Resources) == 0 {
				fmt.Fprintln(out, "First apply. New files create new resources even if a name already exists.")
			}
			expanded := verbose || !interactive || len(plan.Conflicts) > 0
			hasWork := ui.render(plan, expanded)
			if len(plan.Conflicts) > 0 && !opts.Force {
				fmt.Fprintln(out, "Review the plan. Use --force only to accept external edits or recreate missing resources.")
			}
			if dryRun {
				return nil
			}
			if len(plan.Conflicts) > 0 {
				return fmt.Errorf("refusing to apply conflicting changes")
			}
			if !hasWork {
				return nil
			}
			if !yes {
				if !interactive {
					return fmt.Errorf("cannot confirm without a terminal. Use --yes to apply or --dry-run to preview")
				}
				if !ui.confirm(plan, expanded) {
					return fmt.Errorf("apply cancelled")
				}
			}
			// Only intercept signals while writing. Ctrl-C at the confirmation
			// prompt must still terminate the blocking read immediately.
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			err = plan.Execute(ctx, client, func(ch apply.Change) {
				fmt.Fprintf(out, "  %s %s%s\n", completed[ch.Action], ch.File, remote(ch))
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "\nApply complete. Commit %s with your files.\n", lockPath)
			return nil
		},
	}
	c.Flags().BoolVar(&yes, "yes", false, "apply without asking for confirmation")
	c.Flags().BoolVar(&yes, "auto-approve", false, "alias for --yes")
	c.Flags().BoolVarP(&verbose, "verbose", "v", false, "show unchanged resources and full field values")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "preview without writing to Cloud or the lockfile")
	c.Flags().BoolVar(&opts.Force, "force", false, "overwrite external edits or recreate missing resources after review")
	c.Flags().BoolVar(&opts.Prune, "prune", false, "archive agents and delete skills missing within the selected paths")
	c.Flags().StringVar(&lockFile, "lock-file", apply.DefaultLockFile, "use a specific lockfile and skip parent directory lookup")
	return c
}

// findApplyRoot returns the path to the project and the caller's path
// within it. Both are "." on a first apply, even inside a Git repository.
func findApplyRoot() (root, prefix string, err error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	// The shell's PWD can include symlinks. Match the physical parents
	// visited by ".." so the same checkout always produces the same keys.
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", "", err
	}
	root, prefix = ".", "."
	for {
		if _, err := os.Lstat(filepath.Join(root, apply.DefaultLockFile)); err == nil {
			return root, prefix, nil
		} else if !os.IsNotExist(err) {
			return "", "", err
		}
		// A worktree has a .git file instead of a directory.
		if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil || filepath.Dir(dir) == dir {
			return ".", ".", nil
		} else if !os.IsNotExist(err) {
			return "", "", err
		}
		root = filepath.Join(root, "..")
		prefix = filepath.Join(filepath.Base(dir), prefix)
		dir = filepath.Dir(dir)
	}
}

func init() { rootCmd.AddCommand(newApplyCmd()) }

var symbols = map[apply.Action]string{
	apply.Create: "+", apply.Update: "~", apply.Unchanged: " ", apply.Refresh: "~",
	apply.Archive: "-", apply.Delete: "-", apply.Forget: "-",
}
var completed = map[apply.Action]string{
	apply.Create: "created", apply.Update: "updated", apply.Refresh: "refreshed",
	apply.Archive: "archived", apply.Delete: "deleted", apply.Forget: "forgot",
}

func remote(ch apply.Change) string {
	if ch.ID == "" {
		return ""
	}
	if ch.Version > 0 {
		return fmt.Sprintf("  %s v%d", ch.ID, ch.Version)
	}
	return "  " + ch.ID
}
