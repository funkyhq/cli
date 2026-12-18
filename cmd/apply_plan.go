package cmd

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/funkyhq/cli/internal/apply"
	"github.com/funkyhq/cli/internal/project"
)

// All prompts share a reader so an answer buffered during discovery is
// still available at the plan confirmation.
type applyUI struct {
	in      *bufio.Reader
	out     io.Writer
	verbose bool
}

func (ui applyUI) answer() string {
	line, err := ui.in.ReadString('\n')
	if err != nil && err != io.EOF {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(line))
}

func (ui applyUI) includeNew(root string, found []project.Candidate) bool {
	fmt.Fprintf(ui.out, "Untracked resources under %s:\n", root)
	for _, f := range found {
		fmt.Fprintf(ui.out, "  %-6s ./%s\n", f.Kind, f.Path)
	}
	fmt.Fprint(ui.out, "Add to this apply? (y)es / (n)o: ")
	switch ui.answer() {
	case "y", "yes":
		return true
	}
	return false
}

func (ui applyUI) confirm(plan *apply.Plan, expanded bool) bool {
	details := false
	for _, ch := range plan.Changes {
		if len(ch.Diff) > 0 {
			details = true
			break
		}
	}
	for {
		fmt.Fprint(ui.out, "\nApply these changes? (y)es / (n)o")
		if details {
			fmt.Fprint(ui.out, " / (d)etails")
		}
		fmt.Fprint(ui.out, ": ")
		switch ui.answer() {
		case "y", "yes":
			return true
		case "d", "details":
			if !details {
				return false
			}
			expanded = !expanded
			ui.render(plan, expanded)
		default:
			return false
		}
	}
}

// render returns whether the plan has changes to confirm.
func (ui applyUI) render(plan *apply.Plan, expanded bool) bool {
	counts := map[apply.Action]int{}
	for _, ch := range plan.Changes {
		counts[ch.Action]++
		if ch.Action == apply.Unchanged && !ui.verbose {
			continue
		}
		fmt.Fprintf(ui.out, "  %s %-9s %s", symbols[ch.Action], ch.Action, ch.File)
		if ch.Name != "" {
			fmt.Fprintf(ui.out, "  %q", ch.Name)
		}
		fmt.Fprint(ui.out, remote(ch))
		if !expanded && ch.Action == apply.Update {
			var hints []string
			for _, d := range ch.Diff {
				if key, _, ok := strings.Cut(d, ": "); ok {
					hints = append(hints, key)
				}
			}
			if len(hints) > 0 {
				fmt.Fprintf(ui.out, "  [%s]", strings.Join(hints, ", "))
			}
		}
		fmt.Fprintln(ui.out)
		// Keep irreversible consequences visible even in the compact view.
		if expanded || ch.Action == apply.Delete || ch.Action == apply.Archive {
			for _, d := range ch.Diff {
				if !ui.verbose {
					d = compactDetail(d)
				}
				fmt.Fprintln(ui.out, "      "+d)
			}
		}
	}
	for _, warning := range plan.Warnings {
		fmt.Fprintln(ui.out, "Warning:", warning)
	}
	fmt.Fprintf(ui.out, "\nPlan: %d to create, %d to update, %d unchanged", counts[apply.Create], counts[apply.Update], counts[apply.Unchanged])
	if counts[apply.Refresh] > 0 {
		fmt.Fprintf(ui.out, ", %d to refresh in the lockfile", counts[apply.Refresh])
	}
	for _, action := range []apply.Action{apply.Archive, apply.Delete, apply.Forget} {
		if counts[action] > 0 {
			fmt.Fprintf(ui.out, ", %d to %s", counts[action], action)
		}
	}
	fmt.Fprintln(ui.out, ".")
	for _, msg := range plan.Conflicts {
		fmt.Fprintln(ui.out, "Conflict:", msg)
	}
	if counts[apply.Unchanged] == len(plan.Changes) {
		fmt.Fprintln(ui.out, "No changes.")
		return false
	}
	return true
}

// For long edits, keep the first difference in view on both sides. Just
// cutting off the line can hide the entire new value of a system prompt.
func compactDetail(line string) string {
	const limit = 160
	if r := []rune(line); len(r) <= limit {
		return line
	}
	const hint = " (use --verbose for full values)"
	field, values, _ := strings.Cut(line, ": ")
	from, to, update := strings.Cut(values, " → ")
	if !update {
		return string([]rune(line)[:limit]) + "…" + hint
	}
	left, right := []rune(from), []rune(to)
	common := 0
	for common < min(len(left), len(right)) && left[common] == right[common] {
		common++
	}
	excerpt := func(value []rune) string {
		start := max(0, common-24)
		end := min(len(value), start+limit/2)
		s := string(value[start:end])
		if start > 0 {
			s = "…" + s
		}
		if end < len(value) {
			s += "…"
		}
		return s
	}
	return field + ": " + excerpt(left) + " → " + excerpt(right) + hint
}
