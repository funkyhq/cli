# funky

Keep Funky Cloud agents in YAML and skills in folders. Run `funky apply .` to review a plan and
apply it. Commit `funky-lock.json` alongside your files so collaborators and CI update the same
Cloud resources.

To upload changes automatically on GitHub, run [`funky init --ci`](#github-actions).

## Install

```bash
npm install -g @funky-dev/cli
```

You can also download a binary for macOS, Linux or Windows from the
[latest release](https://github.com/funkyhq/cli/releases/latest), or use Go.

```bash
go install github.com/funkyhq/cli/cmd/funky@latest
```

`funky --version` shows the installed version.

## Quick start

Run these commands in your repository. In the browser, sign in to Funky Cloud, select
your organization and project, and approve this computer.

```bash
funky login
funky whoami
funky init
```

In the [Cloud console](https://console.funky.dev), connect a harness to that project under
**Agents → Access tokens**. If you connected Codex, save this as `agents/reviewer.yaml`.

```yaml
harness: codex
model: gpt-6.2-sol
system_prompt: |
  Review the changes for regressions.
  Include the file and line number for each finding.
```

```bash
funky apply --dry-run .
funky apply .
git add agents/reviewer.yaml funky-lock.json
```

Type `d` to toggle field details and `y` to approve. The first apply creates an agent named `reviewer` at version 1.
Edit its prompt and reapply to update the same ID. Applying the same configuration again leaves its
version unchanged.

## Login and project selection

- Run `funky login` again to switch projects or replace a login from the old backend.
  `funky whoami` checks the active login with Cloud.
- For SSH or a machine without a browser, run `funky login --no-browser`. Open the link
  on a trusted device. Paste the one-time code only into the terminal that requested it.
- Approval lasts 90 days. It lets this device list harnesses and manage agent configs and
  skills in the selected project. Run `funky logout` or revoke the device in **Settings → CLI sessions**.
- `FUNKY_API_KEY` takes precedence over a saved login. Unset it to use your browser login.

## Choose what to apply

Run your **first apply from the project root**. Funky looks for `funky-lock.json` in the
current directory and then its parents, stopping at the Git root. The nearest lockfile
defines the project root. If none exists, Funky starts in the current directory.

Pass paths relative to where you run the command. For example, from `agents/`,
`funky apply reviewer.yaml` updates the same agent as `funky apply agents/reviewer.yaml`
from the root. No project manifest is required.

| Command | Selection |
| --- | --- |
| `funky apply .` | Search the current directory and its subdirectories for agents and skills. |
| `funky apply agents/reviewer.yaml` | Apply one agent and the skills it references, wherever they live. |
| `funky apply agents/ .claude/skills/` | Search both directories recursively and include referenced skills. |
| `funky apply tools/review` | Upload just that skill if the folder contains `SKILL.md`. |
| `funky apply --yes` | Reapply tracked resources and their dependencies. Use `--yes .` to discover new resources too. |

At a terminal, `funky apply` loads tracked resources and their dependencies, then offers to
include any untracked agents and skills it finds under the project root. Answering `n` keeps
the plan limited to the tracked selection. You'll still review the plan before any writes.
Explicit paths skip the discovery prompt. With no paths, `--dry-run` and `--yes` follow only
tracked resources and their dependencies. Use `funky apply --dry-run .` to preview new files too.

Interactive plans start with a summary. Type `d` or `details` to expand or collapse the
changes, then `y` or `yes` to approve. Use `--verbose` (`-v`) to show unchanged resources
and full field values. Dry runs and unattended runs show field changes automatically.
Without a terminal, use `--yes` to apply.

Directory searches and skill globs skip hidden directories (including `.claude` and
`.agents`), `node_modules` and `vendor`. To include a hidden directory, pass its path
explicitly or reference it in an agent, for example `../.claude/skills/*`. Already tracked
resources in hidden directories still receive updates when in scope.

A skill is a folder containing `SKILL.md`. Bundles exclude dotfiles, hidden subdirectories
and tooling directories (`node_modules`, `vendor`, `__pycache__`, `venv`, `dist`, `build`).
Changes to those files don't trigger a revision. YAML inside the bundle is skill data.
Paths must stay inside the project. Symlinks cannot stand in for resources.

## Agent YAML

Each `.yaml` or `.yml` file directly inside an `agents/` directory defines one agent. Elsewhere,
discovery looks for both `harness` and `model` at the top level. Naming a YAML file explicitly
always validates it as an agent. Only `harness` and `model` are required. The CLI checks them
against the project's `GET /v1/harnesses` response.

```yaml
# agents/api.yaml
name: Code reviewer
harness: claude-code
model: claude-haiku-5-5
byok_provider: anthropic
vault_ids: [vlt_team, vlt_github]
system_prompt: |
  Review API changes for backward compatibility.
network:
  type: limited
  allowed_hosts: [github.com, "*.githubusercontent.com"]
packages:
  pip: [ruff]
  npm: ["@types/node@22.0.0"]
skills: [pr-summary]
```

Updates replace the entire configuration. Review the plan for fields that will be cleared.

| Field | Behavior |
| --- | --- |
| `name` | Defaults to the filename without its extension. Display names may repeat. |
| `system_prompt` | Extra instructions for new sessions, up to 16,384 UTF-8 bytes including whitespace. Omit it, set it to `null`, or leave it blank to clear it. |
| `byok_provider` | `anthropic` selects the project's Anthropic key for Claude Code. `null` selects a subscription. Omitting the field preserves the current choice on the same harness and defaults to a subscription on creation or a harness change. |
| `vault_ids` | Up to 50 distinct project vault IDs to use by default in new sessions. Omit to keep the current vaults on update or start with none on creation. Set `vault_ids: []` to clear them. Order doesn't matter. |
| `network` | Defaults to `{type: limited, allowed_hosts: []}`, allowing only the harness's own endpoints. List DNS names for extra HTTPS access, or use `{type: unrestricted}`. |
| `packages` | Lists of public `pip` and `npm` names or exact versions. Both default to empty lists. |
| `skills` and `skill_ids` | Local [skill references](#skills) and existing Cloud skill IDs. Omitting both detaches all skills. |
| `skill_versions` | Optional map of IDs in `skill_ids` to exact versions. Funky manages versions for local skill paths. |

**Migrating from the old CLI.** Move the model out of `inference`, choose a matching `harness`,
rename `systemPrompt` to `system_prompt`, and replace `allowlist` and `domains` with `limited` and
`allowed_hosts`. Remove unsupported fields such as `metadata`, `setupCommands`, `credentials` and
`resources`. Unknown fields fail before the CLI contacts Cloud. Review the first plan carefully.
Old name metadata does not link a file to an existing Cloud agent.

## How the lockfile works

The lockfile maps each agent and skill path to its Cloud ID, content hash and last applied
version. Existing skills in older lockfiles start at version 1. The lockfile also records the
API URL and any known organization and project IDs. It contains no API key or prompt text.
Detailed plans **can show prompts**.

- A new path always creates a new resource, even if a console agent has the same display name.
  To rename an agent while keeping its ID, change `name` in place. Moving a file creates a new
  resource. Restore a lost lockfile from Git before applying.
- A missing tracked path in the selection produces a warning. The resource and binding stay
  in place. You can name a deleted file or directory directly, for example
  `funky apply --prune --dry-run agents/retired.yaml`. Review the plan before pruning.
  Pruning permanently archives affected agents, disconnects their Linear integrations
  and deletes **all versions** of each missing skill. Paths outside the selection are
  left alone. Cloud refuses to delete a skill that an active agent still uses.
- If Cloud already matches the YAML but the saved version is stale, apply refreshes only the
  lockfile. If an external edit conflicts with the YAML or the agent was archived, apply stops.
  Review `funky apply --dry-run` and reconcile the YAML. Use `--force` to overwrite external edits
  or create a replacement. Updates always send `expected_version`, including with `--force`.
  A concurrent edit causes a conflict. Cloud has no conditional archive or delete, so the CLI
  rechecks the version immediately before pruning.
- Use one lockfile per project, for example `funky apply --lock-file funky-lock.staging.json`.
  Passing `--lock-file` skips parent lookup and uses the current directory as the project root.
  Cloud does not expose a project ID for API keys. With a nonempty lockfile the CLI requires
  at least one recorded ID to be visible in that project, even with `--force`. If all tracked
  IDs are gone, verify the project before starting a new lockfile.

## Running in CI

### GitHub Actions

Set up automatic uploads at the root of the repository that holds your agents and skills.

```bash
funky init --ci
```

This creates `.github/workflows/funky.yml` and leaves existing files untouched.

1. Save a project API key from the [Cloud console](https://console.funky.dev) as the
   repository's `FUNKY_API_KEY` Actions secret. With GitHub CLI, run `gh secret set FUNKY_API_KEY`
   and paste the key at the prompt.
2. Check that GitHub Actions can commit `funky-lock.json` to the default branch. If branch
   rules prevent that, [use dry runs in CI](#other-ci-systems) and apply locally.
3. Review `funky apply --dry-run .` locally. To discover new skills in a hidden directory,
   add its path to the workflow command, for example `funky apply --yes . .claude/skills/`.
   To limit uploads, replace `.` with the paths to manage.
   Commit the workflow, your resources and any existing `funky-lock.json`
   together. Without the lockfile, the first run creates new resources even when names match.

Each push to the default branch except a lockfile-only change runs `funky apply --yes .`
on the latest checkout. The CLI checks the [selected resources](#choose-what-to-apply),
including files inside each skill. It publishes an edited skill once and updates the pins
of selected agents using that path. An unchanged project causes no writes. The workflow
never forces changes or prunes missing files. You can also
run it manually from **Actions → Apply Funky agents and skills** on the default branch.

The workflow installs a pinned CLI and serializes runs. It commits only the updated
`funky-lock.json`, including after a partial failure. If GitHub rejects the commit,
recover the lockfile from the run's `funky-lock-*` artifact and reconcile it with the
branch **before retrying**.

Check the pinned CLI version before applying agents with default vaults. CLI v0.3.1
rejects `vault_ids` in YAML and can clear default vaults on update.

**Current limitation.** Keep agents with Funky credit billing out of automatic updates.
A full replacement can switch billing to a subscription.

### Other CI systems

Set `FUNKY_API_KEY` to a project API key from the Cloud console using your CI secret store.
Use `funky apply --dry-run .` from the project root for previews. It includes new files, reports
conflicts and exits successfully without writing. Invalid YAML and API errors still fail.

If CI applies changes, **commit and push the updated `funky-lock.json` after every apply**, even
when a later step fails. Each completed change is saved immediately. Discarding the lockfile
can cause the next run to create duplicate agents or skill uploads.

1. Run one writer at a time per project. Check out the latest branch, including the previous
   run's lockfile, after the job gets its turn.
2. Run `funky apply --yes .` to include new files. `--auto-approve` is an alias for `--yes`.
3. In a step that runs even on failure, stage the lockfile, commit any changes and push them
   to the branch the next run will use. Skip runs triggered solely by lockfile commits.

If CI cannot push the lockfile, use dry runs there and apply locally. After an interrupted
request, check Cloud for a completed creation before retrying with the saved lockfile.

## Skills

A skill can live in any subdirectory of the project. Discovery ignores a `SKILL.md` at
the project root and continues searching subdirectories. For example, create
`.claude/skills/pr-summary/SKILL.md` with this content.

```markdown
---
name: pr-summary
description: Summarize the changes and risks in a code review.
---

Explain what changed, who it affects, and how to test it.
```

The name must match the folder. Use lowercase letters, digits and single hyphens.
Reference skill folders relative to the **agent file**, using forward slashes.

```yaml
# agents/reviewer.yaml
harness: codex
model: gpt-6.2-sol
skills:
  - ../.claude/skills/pr-summary
  # - "../packages/*/skills/*"  # Include all skills under each package.
```

A bare name like `pr-summary` still means `skills/pr-summary` at the project root.
Use `./pr-summary` for a sibling of the agent file. A glob such as `../tools/**/SKILL.md`
can match multiple levels. Only skill folders count and an unmatched reference fails the
plan. Paths that point to the same skill from different agents share one upload.

Each agent can use up to 32 skills with unique names, totaling at most 256 files and
2 MiB expanded. Skill folders may contain regular files and directories. Symlinks are rejected.

### Skill versions

The first upload creates a skill at version 1. Editing a file, path or executable bit publishes
a revision under the same ID. Cloud reuses the current version for an identical normalized ZIP.
Funky saves the returned version before updating each selected agent that references the
folder. Applying just the skill leaves agent pins unchanged. Run `funky apply .` from the
project root to update all agents that reference the edited folder. Existing sessions keep
their files.

Use `skill_ids` to attach skills already in Cloud. A new selection defaults to the latest
version. An existing selection keeps its pin. To upgrade or roll back to a particular version,
list the ID in both fields.

```yaml
skill_ids: [skill_0123456789abcdef0123456789abcdef]
skill_versions:
  skill_0123456789abcdef0123456789abcdef: 2
```

## Development

```bash
go test ./...
go run ./cmd/funky --help
```

By default the CLI signs in at `https://console.funky.dev` and applies changes at
`https://api.funky.dev`. For a local server that hosts both services, set `FUNKY_API_URL` to
its base URL. Override `FUNKY_CONSOLE_URL` for a separate login service and `FUNKY_PLATFORM_URL`
for a separate browser app. Use a dedicated `FUNKY_CONFIG_DIR` to keep local logins separate.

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
