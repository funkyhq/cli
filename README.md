# funky

Keep Funky Cloud agents in YAML and skills in folders. Run `funky apply` to review a plan and
apply it. Commit `funky-lock.json` alongside your files so collaborators and CI update the same
Cloud resources.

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
funky apply --dry-run
funky apply
git add agents/reviewer.yaml funky-lock.json
```

Type `yes` after reviewing the plan. The first apply creates an agent named `reviewer` at version 1.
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

## Agent YAML

Each `.yaml` or `.yml` file directly inside `agents/` defines one agent. Only `harness` and `model`
are required. The CLI checks them against the project's `GET /v1/harnesses` response.

```yaml
# agents/api.yaml
name: Code reviewer
harness: claude-code
model: claude-haiku-5-5
byok_provider: anthropic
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
| `network` | Defaults to `{type: limited, allowed_hosts: []}`, allowing only the harness's own endpoints. List DNS names for extra HTTPS access, or use `{type: unrestricted}`. |
| `packages` | Lists of public `pip` and `npm` names or exact versions. Both default to empty lists. |
| `skills` and `skill_ids` | Local folder names and existing Cloud upload IDs. Omitting both detaches all skills. |

**Migrating from the old CLI.** Move the model out of `inference`, choose a matching `harness`,
rename `systemPrompt` to `system_prompt`, and replace `allowlist` and `domains` with `limited` and
`allowed_hosts`. Remove unsupported fields such as `metadata`, `setupCommands`, `credentials` and
`resources`. Unknown fields fail before the CLI contacts Cloud. Review the first plan carefully.
Old name metadata does not link a file to an existing Cloud agent.

## How the lockfile works

The lockfile maps each path, such as `./agents/api.yaml`, to its Cloud ID, a content hash, and for
agents the last applied version. It also records the API URL and any known organization and
project IDs. It contains no API key or prompt text. The plan itself **does** show prompts.

- A new path always creates a new resource, even if a console agent has the same display name.
  To rename an agent while keeping its ID, change `name` in place. Moving a file creates a new
  resource. Restore a lost lockfile from Git before applying.
- A missing path produces a warning. The resource and binding stay in place. Review
  `funky apply --prune --dry-run` before using `--prune`. Pruning permanently archives affected
  agents, disconnects their Linear integrations and deletes tracked skill uploads that are no
  longer declared. Cloud refuses to delete a skill that an active agent still uses.
- If Cloud already matches the YAML but the saved version is stale, apply refreshes only the
  lockfile. If an external edit conflicts with the YAML or the agent was archived, apply stops.
  Review `funky apply --dry-run` and reconcile the YAML. Use `--force` to overwrite external edits
  or create a replacement. Updates always send `expected_version`, including with `--force`.
  A concurrent edit causes a conflict. Cloud has no conditional archive, so the CLI rechecks
  the version immediately before archiving.
- Use one lockfile per project, for example `funky apply --lock-file funky-lock.staging.json`.
  Cloud does not expose a project ID for API keys. With a nonempty lockfile the CLI requires
  at least one recorded ID to be visible in that project, even with `--force`. If all tracked
  IDs are gone, verify the project before starting a new lockfile.

## Running in CI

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

Put each skill in a folder directly under `skills/`. For example, create `skills/pr-summary/SKILL.md`
with this content.

```markdown
---
name: pr-summary
description: Summarize the changes and risks in a code review.
---

Explain what changed, who it affects, and how to test it.
```

The name must match the folder. Use lowercase letters, digits and single hyphens. Include
`skills: [pr-summary]` in the agent YAML. You can also list existing project uploads under
`skill_ids`. Each agent can use up to 32 skills with unique names, totaling at most 256 files
and 2 MiB expanded. Skill folders may contain regular files and directories. Symlinks are rejected
and `.DS_Store` is skipped.

The CLI uploads changed folders as ZIPs before applying agents. Every upload gets a new ID.
Changing file contents, paths or executable bits updates all agents that reference the folder
in the same apply. Old uploads and explicitly referenced IDs stay in Cloud.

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
