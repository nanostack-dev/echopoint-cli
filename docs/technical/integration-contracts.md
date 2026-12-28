# Integration contracts

## API contract

Echopoint owns the API schema. This repository stores a stripped copy at `internal/api/openapi.yaml`; it contains the complete contract needed for ordinary standalone development. Update the owning Echopoint contract first for API changes. Obtain the approved source `cmd/http/openapi.yaml` from the companion checkout or an identified upstream commit, then run from this repository root:

```sh
python3 scripts/strip_gotype.py /path/to/approved/openapi.yaml internal/api/openapi.yaml
(cd internal/api && go generate ./...)
```

The script removes `x-go-type` and `x-go-type-import` references to server-private Go types. The generation directive and config live in [gen.go](../../internal/api/gen.go) and [oapi-codegen.yaml](../../internal/api/oapi-codegen.yaml); edit those owners and the schema, then regenerate `client.gen.go` rather than editing generated code.

Product administration, including Cloud fleet settings, belongs only to the browser administration panel: do not add CLI commands or administrator login modes for `/administrations` routes. The generated client still mirrors the complete contract internally. Verify parameter names and a representative configuration workflow when syncing ordinary product capabilities; preserve explicit organization/environment selection where applicable. The `x-ai-tool` and `x-ai-danger` annotations are read by the API's remote MCP server, not by this CLI ([MCP](../mcp.md)).

Every Echopoint-owned collection is a cursor-paginated `POST .../search` operation (`searchFlows`, `searchCollections`, `searchSpecs`, ...) and its `GET` list is deprecated but still served. The CLI reads only the searches; see [cursor-paginated listings](pagination.md). The Anchor-backed collections (members, invitations, API keys) have cursor searches too (`searchOrganizationMembers`, `searchOrganizationInvitations`, `searchMyInvitations`, `searchAPIKeys`). The CLI has no member, invitation or API-key listing command ([CONTEXT.md](../../CONTEXT.md) names no such capability, so none is invented), so nothing here reads those searches.

An operation the contract serves to the web app only, with no `x-ai-tool`, such as `getMonitorCloudBudget` (`GET /monitors/cloud-budget`), gets no CLI command; the generated client still has its method. The `/monitors` operations keep the `FlowSchedule` operation IDs of the former `/flow-schedules` paths, so generated names (`ListFlowSchedules`, ...) differ from the CLI noun `monitor`.

## Embedded libraries and Action

Upgrade runner behavior with `go get github.com/nanostack-dev/echopoint-runner@vX.Y.0` and `go mod tidy`, then use `feat:` or `fix:` so the CLI release ships it. The ephemeral claim declares the embedded runner's `capabilities` (`jobrunner.Capabilities()`); Echopoint refuses a Job whose flow declares a secret output with 409 `RUNNER_UPGRADE_REQUIRED` unless it includes `secret_outputs` (Echopoint ADR-0019). The embedded runner also declares `email_wait` (since runner v0.108.0): Echopoint refuses a Job with an `email_wait` node to a claim without it, with the same 409 (ADR-0030). It declares `contract_nodes` since runner v0.118.0: a function flow with `input`/`output` nodes, or a flow that calls one, gets the same 409 without it (Echopoint ADR-0037; CLI v7.0.0 pinned v0.117.0 and was refused). It declares `postgres_rollback` since runner v0.131.0: `step run --writes rollback` needs it (409 `RUNNER_UPGRADE_REQUIRED` otherwise); `step run` posts `runFlowStep` with `runner_type=ephemeral`, claims the Job with the same claim as `flow run`, and is covered by `TestIntegration_StepRunPostsAnEphemeralStepRunThenClaimsAndReports`. It declares `follow_redirects` since runner v0.177.0: a `request` or `sse` step that sets the field, `true` or `false`, gets the same 409 without it. The API must know a capability before a CLI that declares it is released, because it refuses the whole claim otherwise. The browser capabilities `browser_node`, `browser_page_settings`, `browser_video` (runner v0.171.0) and `browser_page_errors` (runner v0.172.0) depend on the machine, so `jobrunner.Capabilities()` never lists them. `flow run` reads the launched flow and its functions, starts Chromium when one has a `browser` step, and only then declares the four and sets `jobrunner.Config.Browsers`, which also uploads the videos with the Job token. A machine without Chromium gets one error before the claim: Echopoint fails a Job for good when a claim lacks a capability. `bash_node` stays undeclared: the CLI never runs bash. When Echopoint gates a node type on a new capability, pin a runner that declares it and add it to `TestIntegration_EphemeralClaimDeclaresEveryGatedCapability` in the same release. Kit updates similarly pin `github.com/nanostack-dev/echopoint-kit` and require spec regression verification.

**Unrecorded runs.** [`flow_run_unrecorded.go`](../../internal/commands/flow_run_unrecorded.go) launches with `record` false, `ephemeral_job_version` 2 and the names in `replaced_inputs`, never a value. Version 2 is the guard against an Echopoint that does not know `record`: it refuses the launch and stores nothing, either with 400 `EPHEMERAL_JOB_VERSION_REQUIRED` or, because it checks a request against its contract first, with 400 `BAD_REQUEST` that names `/ephemeral_job_version`. The CLI reads both, and runs nothing unless the answer has `recorded` false. The names in 400 `REPLACED_INPUT_NOT_READ` are how the CLI learns what a flow reads; for `-f` [`reads.go`](../../internal/localflow/reads.go) has the same rule as `RunScope.Reads` of Echopoint. The claimed Job gets the values with `jobrunner.Job.ReplaceInputs`, and `jobrunner.Config.Unrecorded` sends heartbeats and one discard in place of events, videos and the completion. A run without `--no-record` and without a replaced value keeps version 1 and sends none of the new fields (`TestAPlainRunSendsNothingNew`).

`flow run -f` uses the runner without a control plane, through `pkg/runner.Run`, with the options of a claimed Job except the HTTP call limit. What a launch adds to a stored flow has no counterpart there, so [`internal/localflow`](../../internal/localflow/steps.go) lists the step kinds that run without it and refuses every other one, a new kind of the compiler included. When a runner upgrade brings a kind, decide there whether it runs locally. The versions of the runner, `pkg/flowdsl` and saltimbanque must stay those that the runner release was tested with; the install command in the error reads the version of saltimbanque from the binary.

The Action invokes `echopoint flows run <ids> -o json ...`. Its flags, stdout result JSON and exit codes `0/1/2/3/4` are compatibility contracts pinned by [flow-run goldens](../../internal/commands/flow_run_golden_test.go). `flows` remains a permanent alias of `flow`. Every CLI release repoints Action `v1` to the released commit; changing the Action's breaking input contract requires an intentional `ACTION_MAJOR_TAG` change in the release workflow.

Local flow-run summaries project each node and its assertions in one pass through
the generic execution envelope. Keep the runner result's JSON marshal/unmarshal
roundtrip: its custom marshaler is the secret-redaction boundary. Status uses
non-null skip/error field presence, while displayed error text requires a string.
Legacy non-object nodes and malformed assertion lists remain ignored; node IDs
remain sorted and an absent node map yields a non-null empty list.

Status-page save and offline validation share request parsing, with a private
`draftAction` naming which command the factory builds. This enum only routes the
CLI factory; it is not a copied server domain type. Offline validation still
requires no credentials or API call, and saving still writes the private draft.
