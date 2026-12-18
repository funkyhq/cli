package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime/debug"
	"strings"

	"github.com/spf13/cobra"

	"github.com/funkyhq/cli/internal/apply"
	"github.com/funkyhq/cli/internal/auth"
	"github.com/funkyhq/cli/internal/funky"
)

// rootCmd represents the base command when called without any subcommands
var rootCmd = &cobra.Command{
	Use:   "funky",
	Short: "Manage Funky agents as code",
	Long: `Describe agents in YAML and keep each skill in a folder with SKILL.md.
Commit funky-lock.json to share the same Cloud IDs with your team.

  funky login               sign in and select a Cloud project
  funky init                create the agents/ folder
  funky init --ci           set up automatic uploads with GitHub Actions
  funky apply --dry-run .   preview all changes
  funky apply .             review and apply all changes

For CI, set FUNKY_API_KEY to a project key from https://console.funky.dev.
It takes precedence over a saved login.`,
	Version:      buildVersion(),
	SilenceUsage: true,
}

// version is set by release builds (-ldflags "-X ...cmd.version=1.2.3").
var version = ""

// buildVersion is the release version, or the module version `go install`
// records, or "dev" for a local build.
func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return "dev"
}

// Execute adds all child commands to the root command and sets flags appropriately.
// This is called by main.main(). It only needs to happen once to the rootCmd.
func Execute() {
	err := rootCmd.Execute()
	if err != nil {
		os.Exit(1)
	}
}

func apiKey() string { return strings.TrimSpace(os.Getenv("FUNKY_API_KEY")) }

// newClient builds an API client from FUNKY_API_KEY or, failing that, the
// saved login. target names the project it acts on, for the plan header.
func newClient(ctx context.Context) (client *funky.Client, target string, origin apply.Origin, err error) {
	ep := auth.EndpointsFromEnv()
	// This URL is displayed in the plan and committed in the lockfile.
	u, err := url.Parse(ep.API)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, "", origin, errors.New("set FUNKY_API_URL to an HTTP(S) base URL without credentials, query or fragment")
	}
	origin.BaseURL = ep.API
	suffix := ""
	if ep.API != auth.DefaultAPIURL {
		suffix = " at " + ep.API
	}
	if key := apiKey(); key != "" {
		return funky.NewClient(ep.API, funky.StaticToken(key)), "the FUNKY_API_KEY project" + suffix, origin, nil
	}
	tokens, err := loginTokens(ep)
	if err != nil {
		return nil, "", origin, err
	}
	access, err := tokens.Access(ctx)
	if err != nil {
		return nil, "", origin, err
	}
	origin.ProjectID = access.Project.ID
	origin.OrganizationID = access.Org.ID
	return funky.NewClient(ep.API, tokens), access.Target() + suffix, origin, nil
}

// loginTokens uses a saved login only with the console that issued it.
func loginTokens(ep auth.Endpoints) (*auth.TokenSource, error) {
	session, err := auth.Load()
	if errors.Is(err, auth.ErrNotLoggedIn) {
		return nil, fmt.Errorf("%w: run `funky login` (or set FUNKY_API_KEY)", err)
	}
	if err != nil {
		return nil, err
	}
	if session.Console != ep.Console {
		return nil, fmt.Errorf("logged in to %s, not %s: run `funky login`", session.Console, ep.Console)
	}
	return &auth.TokenSource{
		Console: auth.NewConsole(ep.Console), Credential: session.Credential,
		ProjectID: session.Project.ID, OrganizationID: session.Org.ID,
	}, nil
}
