# Running flows in CI: `echopoint flows run` and the GitHub Action

`echopoint flows run` is the same command as `echopoint flow run`: `flows` is a permanent alias
of `flow`. The GitHub Action runs `echopoint flows run ... -o json`, and that invocation, its
flags, its JSON on stdout and its exit codes do not change.

To ask EchoPoint to run a flow on Cloud or a Self-hosted runner and return without waiting,
use `echopoint flow launch` instead; `flow run` is for the **Ephemeral** runner this page is about.

The Action still runs stored flows. To run a flow file of the repository without an account, such as a
browser test of a pull request, call `echopoint flow run -f` yourself
([Run a flow file](flows.md#run-a-flow-file)). A stored flow with a browser step runs in the Chrome or
Chromium of the CI worker, which the Ubuntu images of GitHub have.

The Action records its runs in Echopoint. That changes when the workflow sets a variable
`ECHOPOINT_VALUE_<name>` or `ECHOPOINT_SECRET_<name>` for a value that the flow reads, or when an
earlier step writes `.echopoint/local.yaml`: the run then tests with that value, for example another
address, and nothing is stored. The log says `Not stored in Echopoint`, and the `execution-id` of such
a run cannot be opened in Echopoint. A `.echopoint/local.yaml` that is committed stops the Action before
a flow runs. See [Run a stored flow without storing the run](flows.md#run-a-stored-flow-without-storing-the-run).

**Redirects.** With a CLI newer than v7.13.0, a step does not follow a redirect unless it sets
`follow_redirects: true`: the 3xx is its result, and a check for `status: 200` fails on it. The Action
downloads the latest CLI by default, so this reaches a workflow without a change to it. Set the field on
the steps that must follow ([Redirects](flows.md#redirects)), or pin `cli-version: v7.13.0` until you have:
that version and older ones follow redirects, and refuse a flow that has the field.

Run Echopoint flows from any CI/CD system as **ephemeral runner** executions. The flow runs
on your CI worker. Echopoint creates a one-shot Job for the execution and delivers its resolved
inputs only when the CLI claims that Job. The CLI reports progress, renews the Job lease, and
completes it using the one-Job token. The flow is: launch → claim → run and report.

## Required API key scopes

Create an organization API key with this scope:

| Scope | Why it is needed |
|-------|------------------|
| `flows:execute` | Launch an ephemeral execution and claim its one-shot Job. The claim returns the runnable flow, resolved inputs, and a token scoped to that Job. |

The CLI uses the Job token for events, heartbeats, and completion. It does not need
`runner:claim` or `runner:complete` on the API key.

### Secret boundary (read this)

For `runner_type = ephemeral`, `flows:execute` grants the right to claim the Job and receive its
resolved inputs, including secrets referenced by the selected environment. Those values are
delivered once to the CI worker so the flow can run locally. They are:

- present only in the one-time claim response on the worker,
- never logged by the CLI, runner, or action (the API key is masked via `::add-mask::`),
- never written to `$GITHUB_OUTPUT` or the step summary.

Use a dedicated, least-privilege organization API key for CI and store it as a repository secret.

## GitHub Action

```yaml
- uses: nanostack-dev/echopoint-cli@v1
  with:
    api-key: ${{ secrets.ECHOPOINT_API_KEY }}
    organization-id: ${{ secrets.ECHOPOINT_ORG_ID }}
    flow-id: flow_abc123
```

### Inputs

| Input | Required | Default | Description |
|-------|----------|---------|-------------|
| `api-key` | yes | — | API key with `flows:execute`. |
| `organization-id` | yes | — | Echopoint organization ID. |
| `flow-id` | one of | — | A single flow ID. Mutually exclusive with `flow-ids` / `tags`. |
| `flow-ids` | one of | — | Comma- or newline-separated flow IDs. Mutually exclusive with `flow-id` / `tags`. |
| `tags` | one of | — | Comma- or newline-separated flow tags; runs the tests with them, never a function or an automation. Mutually exclusive with `flow-id` / `flow-ids`. Also requires `flows:read`. |
| `match-mode` | no | `any` | Tag match mode when using `tags`: `any` or `all`. |
| `ignore-modules` | no | `false` | No effect since the CLI after v8.1.0: `tags` runs only tests. Still passed on, for a workflow that pins an older `cli-version`. `true` or `false`. |
| `api-url` | no | CLI default | Echopoint API base URL, e.g. `https://apidev.echopoint.dev`. |
| `environment` | no | — | Environment key for resolved inputs/env. |
| `cli-version` | no | `latest` | `echopoint` CLI release to download. |
| `poll-timeout` | no | `300` | Max seconds to wait for all flows. |
| `parallel` | no | `1` | Number of flows to run concurrently (must be ≥ 1). |
| `max-flows` | no | CLI default (`50`) | With `tags`, the most flows the tags may match before the run is refused (1–1000). |

Exactly one of `flow-id`, `flow-ids`, or `tags` is required; `parallel >= 1` is validated
**before** any launch. Selecting by `tags` additionally requires the API key to have `flows:read`
(the flows are resolved through flow search).

### Outputs

| Output | Description |
|--------|-------------|
| `execution-id` | Execution ID for a single-flow run. |
| `execution-ids` | Comma-separated execution IDs for a multi-flow run. |
| `status` | Aggregate status: `completed`, `failed`, or `error`. |
| `success` | `true` only if all flows completed successfully. |
| `results-json` | Raw JSON output from `echopoint flows run`. |

The action captures the CLI exit code, parses JSON outputs, writes `$GITHUB_OUTPUT` and
`$GITHUB_STEP_SUMMARY`, and then exits with the **original CLI exit code**.

### Examples

Default single flow:

```yaml
- uses: nanostack-dev/echopoint-cli@v1
  with:
    api-key: ${{ secrets.ECHOPOINT_API_KEY }}
    organization-id: ${{ secrets.ECHOPOINT_ORG_ID }}
    flow-id: flow_abc123
```

Multiple flows with bounded parallelism:

```yaml
- uses: nanostack-dev/echopoint-cli@v1
  with:
    api-key: ${{ secrets.ECHOPOINT_API_KEY }}
    organization-id: ${{ secrets.ECHOPOINT_ORG_ID }}
    flow-ids: |
      flow_abc123
      flow_def456
      flow_ghi789
    parallel: '2'
```

Run a tagged suite against a specific environment (e.g. a post-deploy smoke gate):

```yaml
- uses: nanostack-dev/echopoint-cli@v1
  with:
    api-key: ${{ secrets.ECHOPOINT_API_KEY }}
    organization-id: ${{ secrets.ECHOPOINT_ORG_ID }}
    api-url: https://apidev.echopoint.dev
    tags: anchor
    match-mode: any
    parallel: '3'
```

`tags` runs only the flows whose role is `test`. To run a function or an automation, such as a deploy, give its id with `flow-id` or `flow-ids` ([roles](flows.md#flow-role)). Automations are left out only when Echopoint stores the role `automation`; an older Echopoint answers `test` for them.

> **Changed after CLI v8.1.0.** `tags` no longer runs functions. Workflows that pass `ignore-modules` keep working.

Run against an environment:

```yaml
- uses: nanostack-dev/echopoint-cli@v1
  with:
    api-key: ${{ secrets.ECHOPOINT_API_KEY }}
    organization-id: ${{ secrets.ECHOPOINT_ORG_ID }}
    flow-id: flow_abc123
    environment: staging
```

A run uses the flow as it is now. To run an earlier version again, restore it
in the app's History panel. The `version-id` input was removed in v7.0.0.

Pin specific binary versions and consume outputs:

```yaml
- id: smoke
  uses: nanostack-dev/echopoint-cli@v1
  with:
    api-key: ${{ secrets.ECHOPOINT_API_KEY }}
    organization-id: ${{ secrets.ECHOPOINT_ORG_ID }}
    flow-id: flow_abc123
    cli-version: v1.2.0
- run: echo "status=${{ steps.smoke.outputs.status }} success=${{ steps.smoke.outputs.success }}"
```

## Using the CLI directly (GitHub Actions or any CI)

The action is a thin wrapper around `echopoint flows run`. On any CI system:

```bash
export ECHOPOINT_API_KEY=...          # or --api-key
export ECHOPOINT_ORGANIZATION_ID=...  # or --org

echopoint flows run flow_abc123 \
  --environment staging \
  --parallel 1 \
  --poll-timeout 5m \
  -o json
```

Flags: `-e/--environment`, `--idempotency-key`,
`--poll-timeout` (default `30m`), `--parallel` (default `1`), `-o json`. `-o` is the CLI's global
output flag: `table` (the default) prints a summary on stderr, `json` prints the object below on
stdout, and `yaml` prints the same object as YAML. Auth comes from
`--api-key` / `ECHOPOINT_API_KEY` and `--org` / `ECHOPOINT_ORGANIZATION_ID`
(`--organization-id` still works as a hidden alias of `--org`;
API-key auth takes precedence over any Bearer token). When `GITHUB_ACTIONS=true` the CLI
auto-derives `trigger_type=git` provenance (repository, workflow, job, run ID, run attempt, SHA,
ref, actor) and a stable idempotency key.

### Exit codes

| Code | Meaning |
|------|---------|
| `0` | All flows succeeded. |
| `1` | A flow ran and failed. |
| `2` | Cancelled. |
| `3` | API / runner / contract error. |
| `4` | Timeout. |

For multi-flow runs the CLI continues scheduling the remaining flows after a normal flow
failure and exits with the **highest-severity** code across all results.

### JSON output

With `-o json`, stdout is exactly one JSON object (human-readable progress goes to stderr).

Single flow:

```json
{
  "execution_id": "exec_...",
  "flow_id": "flow_...",
  "status": "completed",
  "success": true,
  "exit_code": 0,
  "duration_ms": 5000,
  "error_message": null,
  "nodes": [
    { "node_id": "n1", "display_name": "Login", "node_type": "request", "status": "completed", "duration_ms": 120, "error_message": null }
  ]
}
```

Multiple flows:

```json
{
  "status": "failed",
  "success": false,
  "exit_code": 1,
  "duration_ms": 8200,
  "results": [ { "execution_id": "...", "flow_id": "...", "status": "completed", "success": true, "exit_code": 0, "duration_ms": 5000, "error_message": null, "nodes": [] } ]
}
```

A node of a browser step that failed on [errors of the page](flows.md#errors-of-the-page) also has
`page_errors`: the text, the step from 0 and the place in the script of each error, at most 50, and
the stack of the first 10.

## Idempotency and retries

Ephemeral launch is idempotent so CI retries do not duplicate side-effecting runs. Pass
`--idempotency-key` (or let GitHub Actions derive one). The server scopes idempotency by
organization, flow, environment key, version ID, runner type, trigger type, and the key digest:

- **Matching key + same scope, execution not terminal** → the original execution is returned.
  The CLI claims its Job once; a second claim is refused, so the flow does not run twice.
- **Matching key + same scope, execution already terminal** → the existing terminal execution is
  returned; the CLI reports the existing result and does **not** re-run the flow.
- **Same key reused with different scoped parameters** (different flow, environment, version,
  trigger, or runner type) → `409 Conflict`.

For multiple flow IDs, an explicit or CI-derived key is treated as a *base* key; the CLI derives
a stable per-flow key so each launch retries safely. A single flow ID uses an explicit key
unchanged, so the caller decides what counts as a retry.

The CI-derived key identifies one step of one job attempt (repository, workflow, job, run ID,
run attempt and `GITHUB_ACTION`, the step id), and it is always per flow, also for a single flow.
So two steps of one job that each run flows launch them separately: a later step that runs a flow
again gets a new execution, not a replay of the first step's result. A retry inside the same step
replays its launch. Up to v4.1.0 the derived key had no step id and a single flow used it
unchanged, so a second single-flow run in the same job got `409 Conflict`
([troubleshooting](development/troubleshooting.md)). If a claim response is lost, the CLI exits
without running the flow. Inspect that execution before retrying: the Job may already be claimed.


Pass `workspace-id: <workspace-id>` to select the workspace used for flow search,
launch and ephemeral claim. The Action forwards it as `ECHOPOINT_WORKSPACE_ID`.
This optional input permits consumer preparation before API enforcement. An API
that enforces workspace selection refuses workspace operations when it is omitted.
