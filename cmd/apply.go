package cmd

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/funkyhq/cli/internal/apply"
	"github.com/funkyhq/cli/internal/project"
)

var (
	autoApprove bool
	dryRun      bool
)

var applyCmd = &cobra.Command{
	Use:   "apply",
	Short: "Create or update the agent configs in agents/ and the skills in skills/",
	Long: `Read every agents/*.yaml file and every skills/*/ folder, and make
Funky match them.

Each file in agents/ is one agent config, named by its file name (or a
name: field). The name is stored in the config's metadata under
"` + project.NameKey + `", which is how later applies find the config to update. A
config whose file is unchanged is left alone; a changed one gets a new
version with only the changed fields. Removing a file does not archive its
config.

Each folder in skills/ is one skill, named by its folder, with a SKILL.md
at its top level, and so is each folder an agent file points at. A new
folder is uploaded as a new skill, a folder whose files changed as the
skill's next version, and an unchanged one is not uploaded. Removing a
folder leaves its skill in place.

An agent file's skills: field lists the skills the agent has: a name for
a folder in skills/, or a path (anything with a slash, such as
agents/skills/pr-summary or ./pr-summary) for a skill folder kept
anywhere else. A path starts from the folder apply runs in. A task gets
the latest version of each skill when it is created, so changing a
skill's files does not change the agent configs that use it.

apply shows the plan and asks for confirmation before changing anything.`,
	Example: `  # agents/researcher.yaml
  inference:
    provider: anthropic
    model: claude-sonnet-5
    maxTokens: 2048
  systemPrompt: You are an autonomous agent in a fresh Linux sandbox.
  network:
    type: unrestricted
  packages:
    pip: [pandas]
  skills: [pr-summary]

  # skills/pr-summary/SKILL.md
  ---
  name: pr-summary
  description: Summarizes a pull request. Use when asked to review one.
  ---
  Run scripts/diff.sh, then write the summary.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		agents, err := project.LoadAgents(".")
		if err != nil {
			return err
		}
		skills, err := project.LoadSkills(".", agents)
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		if len(agents) == 0 && len(skills) == 0 {
			fmt.Fprintf(out, "No agent files in %s/ and no skills in %s/; nothing to apply.\n",
				project.AgentsDir, project.SkillsDir)
			return nil
		}
		client, target, err := newClient()
		if err != nil {
			return err
		}
		ctx := cmd.Context()

		skillChanges, err := apply.PlanSkills(ctx, client, skills)
		if err != nil {
			return err
		}
		changes, err := apply.Plan(ctx, client, agents, skillChanges)
		if err != nil {
			return err
		}
		plan := []section{skillPlan(skillChanges), agentPlan(changes)}
		fmt.Fprintf(out, "Plan for %s:\n", target)
		printSections(out, plan)
		creates, updates, unchanged := tally(plan)
		fmt.Fprintf(out, "\nPlan: %d to create, %d to update, %d unchanged.\n", creates, updates, unchanged)

		if creates+updates == 0 {
			fmt.Fprintln(out, "\nNo changes. Funky matches your files.")
			return nil
		}
		if dryRun {
			return nil
		}
		if !autoApprove && !confirm(cmd.InOrStdin(), out) {
			return fmt.Errorf("apply cancelled")
		}

		// Skills first: an agent config takes a skill by its id, and a
		// new skill has none until it is uploaded. Whatever was done
		// before a failure is shown before the failure is.
		skillResults, err := apply.ApplySkills(ctx, client, skillChanges)
		done := []section{skillsDone(skillResults)}
		if err == nil {
			var results []apply.Result
			results, err = apply.Apply(ctx, client, changes, skillResults)
			done = append(done, agentsDone(results))
		}
		printSections(out, done)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "\nApply complete: %d created, %d updated, %d unchanged.\n", creates, updates, unchanged)
		return nil
	},
}

func init() {
	applyCmd.Flags().BoolVar(&autoApprove, "auto-approve", false, "apply without asking for confirmation")
	applyCmd.Flags().BoolVar(&dryRun, "dry-run", false, "show the plan without applying it")
	rootCmd.AddCommand(applyCmd)
}

var symbols = map[apply.Action]string{apply.Create: "+", apply.Update: "~", apply.Unchanged: " "}

// section is one kind of thing apply manages, as printed: a title over
// one line per skill or agent.
type section struct {
	title string
	lines []line
}

type line struct {
	action apply.Action
	name   string
	// verb is the action as the line words it: "create" in a plan,
	// "created" once done.
	verb   string
	detail string
}

func skillPlan(changes []apply.SkillChange) section {
	s := section{title: "Skills"}
	for _, ch := range changes {
		detail := ch.Skill.Dir
		if ch.Remote != nil {
			detail = fmt.Sprintf("%s v%d", ch.Remote.ID, ch.Remote.Version)
		}
		s.lines = append(s.lines, line{ch.Action, ch.Skill.Name, string(ch.Action), detail})
	}
	return s
}

func agentPlan(changes []apply.Change) section {
	s := section{title: "Agents"}
	for _, ch := range changes {
		detail := ""
		switch ch.Action {
		case apply.Create:
			detail = ch.Agent.File
		case apply.Update:
			detail = fmt.Sprintf("%s v%d: %s", ch.Remote.ID, ch.Remote.Version, strings.Join(ch.Fields, ", "))
		case apply.Unchanged:
			detail = fmt.Sprintf("%s v%d", ch.Remote.ID, ch.Remote.Version)
		}
		s.lines = append(s.lines, line{ch.Action, ch.Agent.Name, string(ch.Action), detail})
	}
	return s
}

// skillsDone and agentsDone list what an apply changed; what it left
// alone was in the plan and is not repeated.
func skillsDone(results []apply.SkillResult) section {
	s := section{title: "Skills"}
	for _, r := range results {
		if a := r.Change.Action; a != apply.Unchanged {
			s.lines = append(s.lines, line{a, r.Change.Skill.Name, string(a) + "d",
				fmt.Sprintf("%s v%d", r.Skill.ID, r.Skill.Version)})
		}
	}
	return s
}

func agentsDone(results []apply.Result) section {
	s := section{title: "Agents"}
	for _, r := range results {
		if a := r.Change.Action; a != apply.Unchanged {
			s.lines = append(s.lines, line{a, r.Change.Agent.Name, string(a) + "d",
				fmt.Sprintf("%s v%d", r.Config.ID, r.Config.Version)})
		}
	}
	return s
}

// printSections prints each section that has lines, a blank line before
// each.
func printSections(out io.Writer, sections []section) {
	for _, s := range sections {
		if len(s.lines) == 0 {
			continue
		}
		fmt.Fprintf(out, "\n%s:\n", s.title)
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		for _, l := range s.lines {
			fmt.Fprintf(w, "  %s %s\t%s\t%s\n", symbols[l.action], l.name, l.verb, l.detail)
		}
		w.Flush()
	}
}

func tally(sections []section) (creates, updates, unchanged int) {
	for _, s := range sections {
		for _, l := range s.lines {
			switch l.action {
			case apply.Create:
				creates++
			case apply.Update:
				updates++
			default:
				unchanged++
			}
		}
	}
	return
}

func confirm(in io.Reader, out io.Writer) bool {
	fmt.Fprint(out, "\nApply these changes? Only 'yes' will be accepted: ")
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil {
		fmt.Fprintln(out) // no answer typed: end the prompt's line
	}
	return strings.TrimSpace(line) == "yes"
}
