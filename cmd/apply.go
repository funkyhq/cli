package cmd

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/funkyhq/cli/internal/apply"
	"github.com/funkyhq/cli/internal/project"
)

func newApplyCmd() *cobra.Command {
	var dryRun, yes bool
	var opts apply.Options
	var lockFile string
	c := &cobra.Command{
		Use:   "apply [.]",
		Short: "Preview and apply agent files and skills to the selected project",
		Long: `Read agents/*.yaml, agents/*.yml and skills/*/ from the current directory.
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

  funky apply --dry-run
  funky apply`,
		ValidArgs: []string{"."},
		Args:      cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			agents, err := project.LoadAgents(".")
			if err != nil {
				return err
			}
			skills, err := project.LoadSkills(".")
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(agents) == 0 && len(skills) == 0 && lockFile != "" {
				if _, err := os.Lstat(lockFile); os.IsNotExist(err) {
					fmt.Fprintln(out, "No agent files or skill folders.")
					return nil
				}
			}
			client, target, origin, err := newClient(cmd.Context())
			if err != nil {
				return err
			}
			lock, err := apply.ReadLock(lockFile, origin)
			if err != nil {
				return err
			}
			plan, err := apply.Build(cmd.Context(), client, lock, agents, skills, opts)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Plan for %s (%s):\n", target, lockFile)
			if len(lock.Resources) == 0 {
				fmt.Fprintln(out, "First apply. New files create new resources even if a name already exists.")
			}
			counts := map[apply.Action]int{}
			for _, ch := range plan.Changes {
				counts[ch.Action]++
				fmt.Fprintf(out, "  %s %-9s %s", symbols[ch.Action], ch.Action, ch.File)
				if ch.Name != "" {
					fmt.Fprintf(out, "  %q", ch.Name)
				}
				fmt.Fprintln(out, remote(ch))
				for _, d := range ch.Diff {
					fmt.Fprintln(out, "      "+d)
				}
			}
			for _, warning := range plan.Warnings {
				fmt.Fprintln(out, "Warning:", warning)
			}
			fmt.Fprintf(out, "\nPlan: %d to create, %d to update, %d unchanged", counts[apply.Create], counts[apply.Update], counts[apply.Unchanged])
			if counts[apply.Refresh] > 0 {
				fmt.Fprintf(out, ", %d to refresh in the lockfile", counts[apply.Refresh])
			}
			for _, action := range []apply.Action{apply.Archive, apply.Delete, apply.Forget} {
				if counts[action] > 0 {
					fmt.Fprintf(out, ", %d to %s", counts[action], action)
				}
			}
			fmt.Fprintln(out, ".")
			if len(plan.Conflicts) > 0 {
				for _, msg := range plan.Conflicts {
					fmt.Fprintln(out, "Conflict:", msg)
				}
				if !opts.Force {
					fmt.Fprintln(out, "Review the plan. Use --force only to accept external edits or recreate missing resources.")
				}
				if dryRun {
					return nil
				}
				return fmt.Errorf("refusing to apply conflicting changes")
			}
			if counts[apply.Unchanged] == len(plan.Changes) {
				fmt.Fprintln(out, "No changes.")
				return nil
			}
			if dryRun {
				return nil
			}
			if !yes && !confirm(cmd.InOrStdin(), out) {
				return fmt.Errorf("apply cancelled")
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
			fmt.Fprintf(out, "\nApply complete. Commit %s with your files.\n", lockFile)
			return nil
		},
	}
	c.Flags().BoolVar(&yes, "yes", false, "apply without asking for confirmation")
	c.Flags().BoolVar(&yes, "auto-approve", false, "alias for --yes")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "preview without writing to Cloud or the lockfile")
	c.Flags().BoolVar(&opts.Force, "force", false, "overwrite external edits or recreate missing resources after review")
	c.Flags().BoolVar(&opts.Prune, "prune", false, "permanently archive agents and delete skills whose tracked paths disappeared")
	c.Flags().StringVar(&lockFile, "lock-file", apply.DefaultLockFile, "resource bindings for this project")
	return c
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

func confirm(in io.Reader, out io.Writer) bool {
	fmt.Fprint(out, "\nApply these changes? Only 'yes' will be accepted: ")
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil {
		fmt.Fprintln(out)
	}
	return strings.TrimSpace(line) == "yes"
}
