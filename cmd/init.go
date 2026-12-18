package cmd

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/funkyhq/cli/internal/project"
)

const workflowPath = ".github/workflows/funky.yml"

//go:embed templates/funky.yml
var workflow string

func newInitCmd() *cobra.Command {
	var ci bool
	c := &cobra.Command{
		Use:   "init",
		Short: "Create the project structure in the current directory",
		Long: `Create an agents/ folder for agent config files. Existing files are left untouched.

Run funky init --ci at the repository root to also create a GitHub Actions
workflow. It applies agent and skill changes pushed to the default branch
and commits funky-lock.json. Set the FUNKY_API_KEY Actions secret first.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			created, err := project.Init(".")
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if !ci {
				if created {
					fmt.Fprintf(out, "Created %s/. Add an agent config as %s/<name>.yaml, then run `funky apply .`.\n",
						project.AgentsDir, project.AgentsDir)
				} else {
					fmt.Fprintf(out, "%s/ already exists; nothing to do.\n", project.AgentsDir)
				}
				return nil
			}
			if created {
				fmt.Fprintf(out, "Created %s/.\n", project.AgentsDir)
			}
			created, err = initWorkflow()
			if err != nil {
				return err
			}
			if !created {
				fmt.Fprintf(out, "%s already exists. Left it unchanged.\n", workflowPath)
				return nil
			}
			fmt.Fprintf(out, "Created %s.\n", workflowPath)
			fmt.Fprintln(out, "Review the files that will be uploaded with `funky apply --dry-run .`.")
			fmt.Fprintln(out, "Set the FUNKY_API_KEY Actions secret and allow Actions to commit funky-lock.json.")
			fmt.Fprintln(out, "Commit the workflow, agents, skills and any existing funky-lock.json. The first push to the default branch starts the upload.")
			return nil
		},
	}
	c.Flags().BoolVar(&ci, "ci", false, "set up automatic uploads with GitHub Actions")
	return c
}

func init() { rootCmd.AddCommand(newInitCmd()) }

func initWorkflow() (bool, error) {
	root, err := os.OpenRoot(".")
	if err != nil {
		return false, err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(workflowPath), 0755); err != nil {
		return false, err
	}
	f, err := root.OpenFile(workflowPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if os.IsExist(err) {
		if info, statErr := root.Lstat(workflowPath); statErr == nil && info.Mode().IsRegular() {
			return false, nil
		}
	}
	if err != nil {
		return false, err
	}

	// Local builds target the first release with recursive discovery.
	v := buildVersion()
	if v == "dev" || strings.HasSuffix(v, "+dirty") {
		v = "0.3.1"
	}
	_, err = f.WriteString(strings.Replace(workflow, "@VERSION", "@v"+v, 1))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = root.Remove(workflowPath)
		return false, err
	}
	return true, nil
}
