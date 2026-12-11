# funky

Manage [Funky Cloud](https://platform.funky.dev) agents as code. Describe each agent in a YAML
file and keep each skill in a folder, then `funky apply` creates or updates them — like
Terraform, for agent configs and skills.

## Install

```bash
npm install -g @funky-dev/cli    # or, without installing: npx @funky-dev/cli login
```

Or download a binary for macOS, Linux or Windows from the
[latest release](https://github.com/funkyhq/cli/releases/latest), or, with Go installed:

```bash
go install github.com/funkyhq/cli/cmd/funky@latest
```

`funky --version` shows the installed version.

## Quick start

```bash
funky login      # opens your browser: sign in, pick a project, approve this machine
funky init       # creates agents/
$EDITOR agents/researcher.yaml
funky apply      # shows the plan, asks, then creates or updates
```

## Agent files

One file per agent config in `agents/`. The fields are the API's agent config fields:

```yaml
# agents/researcher.yaml
inference:
  provider: anthropic
  model: claude-sonnet-5
  maxTokens: 2048
systemPrompt: You are an autonomous agent in a fresh Linux sandbox.
network:
  type: allowlist
  domains: [github.com]
packages:
  pip: [pandas==2.2.0]
setupCommands: []
credentials: []
resources: { cpuCount: 4, memoryMB: 4096 }
skills: [pr-summary]
metadata: { team: research }
```

`inference`, `systemPrompt` and `network` are required; the rest default to empty.
`resources` sizes the agent's sandbox in vCPUs and MiB of memory; a field left out is the
default, 2 vCPUs and 1024 MiB. `skills` lists the [skills](#skills) the agent has, by folder.

An agent is named by its file name, or by a `name:` field. The name is stored in the config's
metadata as `funky.dev/name`, which is how the next `apply` finds the config to update.

`funky apply`:

- creates configs for new files, updates configs whose file changed (sending only the changed
  fields, so each apply adds at most one version), and leaves the rest alone;
- pins each update to the version it planned against, so a config edited elsewhere in the
  meantime fails with a conflict instead of being overwritten;
- never archives anything: removing a file leaves its config in place.

Flags: `--dry-run` shows the plan only; `--auto-approve` skips the confirmation.

## Skills

A skill is a folder of instructions, scripts and reference files that an agent loads when a
task calls for it. One folder per skill. The usual place is `skills/`, beside `agents/`, and
a skill can also live [anywhere else in the repository](#skills-in-other-folders):

```
agents/
  researcher.yaml
skills/
  pr-summary/
    SKILL.md
    scripts/diff.sh
```

Every skill has a `SKILL.md` at its top level, which starts with the skill's name and a
description of what it does and when to use it:

```markdown
---
name: pr-summary
description: Summarizes a pull request. Use when asked to review or describe one.
---

Run `scripts/diff.sh`, then write the summary.
```

The `name` must be the folder's name: lowercase letters, digits and single hyphens.

`funky apply` uploads the skills together with the agent configs:

- a folder with a new name becomes a new skill;
- a folder whose files changed becomes the next version of its skill;
- a folder that has not changed is not uploaded. What counts is each file's path, content and
  executable bit, not its dates or owner;
- removing a folder leaves its skill in place.

A folder updates the skill that has its name. If two skills already have that name, `apply`
stops and lists their ids, because it cannot tell which one the folder means. Skills cannot be
deleted, so the way out is to rename the folder and the `name` in its `SKILL.md`.

A skill holds only plain files and folders (no symlinks), 30 MiB at most. `.DS_Store` files
are left out.

To give an agent a skill, list the folder's name under `skills` in the agent file:

```yaml
# agents/researcher.yaml
skills: [pr-summary]
```

- Every name must be a folder in `skills/`. `apply` sends the id of the skill each folder
  manages, so a new skill and the agent that uses it can go in one `apply`.
- No version is sent. A task gets the latest version of each skill when it is created, so
  changing a skill's files uploads a new version and does not touch the agent config.
- The file is the whole list. Taking a name out takes the skill off the agent, and a file
  with no `skills` clears any that were set through the API, a pinned version included.

### Skills in other folders

A skill does not have to be in `skills/`. Give the agent the folder's path instead of its
name, and `apply` uploads that folder too:

```
agents/
  researcher.yaml
  skills/
    review-team-mr/
      SKILL.md
```

```yaml
# agents/researcher.yaml
skills:
  - pr-summary                    # a name: the folder skills/pr-summary
  - agents/skills/review-team-mr  # a path: this folder
```

- An entry with a `/` in it is a path; one without is a name in `skills/`. For a folder at
  the top of the project, write `./review-team-mr`.
- A path starts from the folder you run `funky apply` in, not from the agent file, and
  cannot start with `/`. `../` works, for a skill kept beside the project.
- The rules for a skill are the same wherever it is: the folder's name is the skill's name
  and the `name` in its `SKILL.md`, and the folder cannot be a symlink.
- Two folders of one project cannot have the same name, wherever they are, because a folder
  updates the skill that has its name.
- Every folder in `skills/` is uploaded, used by an agent or not. A folder anywhere else is
  uploaded only if an agent file points at it.

## Authentication

`funky login` signs the CLI in as you, in one project — run it again to switch projects. The
login lasts 90 days, lives in your OS keychain, and can be revoked with `funky logout` or from
Settings in the web app. `funky whoami` shows who and where the CLI is acting.

On a machine without a browser, `funky login --no-browser` prints a link and asks for the code
the page shows.

In CI, set `FUNKY_API_KEY` to a key from https://platform.funky.dev/api-keys instead; it takes
precedence over a login.

## Development

```bash
go test ./...
go run ./cmd/funky --help
```

`FUNKY_API_URL`, `FUNKY_CONSOLE_URL` and `FUNKY_PLATFORM_URL` point the CLI at non-production
services; `FUNKY_CONFIG_DIR` moves where the login is saved.

## Releasing

Push a version tag; the release workflow builds every platform with
[GoReleaser](https://goreleaser.com), publishes a GitHub release, then publishes
`@funky-dev/cli` to npm (`npm/publish.mjs`; each platform's binary is its own version, like
`0.1.1-darwin-arm64`, which the main version installs as an optional dependency):

```bash
git tag v0.1.0 && git push origin v0.1.0
```

A tag with a suffix (`v0.2.0-rc.1`) becomes a pre-release, on npm's `next` tag. To try the build
locally: `goreleaser release --snapshot --clean && node npm/publish.mjs --dry-run` (output in
`dist/`).
