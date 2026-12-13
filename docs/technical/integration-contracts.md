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

A request file the CLI documents as sent unchanged (`flow create --json`, `flow update --json`) goes out as its bytes through the generated `...WithBody` method, never decoded into a generated type: a decode drops every field the client does not know yet, which lost `runner_labels` (echopoint#1142) while the client lagged the contract. `flow view`, `flow create` and `flow update` print the response body itself in `-o json` and `-o yaml` for the same reason. Flow files compile through `pkg/flowdsl`, which has no `runner_labels` (v0.10.0), so a flow-file update leaves the field out and the API keeps the stored labels.

## Embedded libraries and Action

Upgrade runner behavior with `go get github.com/nanostack-dev/echopoint-runner@vX.Y.0` and `go mod tidy`, then use `feat:` or `fix:` so the CLI release ships it. The ephemeral claim declares the embedded runner's `capabilities` (`jobrunner.Capabilities()`); Echopoint refuses a Job whose flow declares a secret output with 409 `RUNNER_UPGRADE_REQUIRED` unless it includes `secret_outputs` (Echopoint ADR-0019). The embedded runner also declares `email_wait` (since runner v0.108.0): Echopoint refuses a Job with an `email_wait` node to a claim without it, with the same 409 (ADR-0030). It declares `contract_nodes` since runner v0.118.0: a function flow with `input`/`output` nodes, or a flow that calls one, gets the same 409 without it (Echopoint ADR-0037; CLI v7.0.0 pinned v0.117.0 and was refused). It declares `postgres_rollback` since runner v0.131.0: `step run --writes rollback` needs it (409 `RUNNER_UPGRADE_REQUIRED` otherwise); `step run` posts `runFlowStep` with `runner_type=ephemeral`, claims the Job with the same claim as `flow run`, and is covered by `TestIntegration_StepRunPostsAnEphemeralStepRunThenClaimsAndReports`. When Echopoint gates a node type on a new capability, pin a runner that declares it and add it to `TestIntegration_EphemeralClaimDeclaresEveryGatedCapability` in the same release. Kit updates similarly pin `github.com/nanostack-dev/echopoint-kit` and require spec regression verification.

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
