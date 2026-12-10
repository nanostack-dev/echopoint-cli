# Domain context

| Term | Meaning |
| --- | --- |
| Profile | Local API target and credentials selection; distinct from an environment. |
| Organization | Tenant scope selected for API operations; `--org` is the visible flag. |
| Environment | Named overlay of variables, one entry of the organization's catalog (Echopoint ADR-0043). A shared environment is seen by every workspace; a workspace environment by its workspace only. A name is unique in the organization. |
| Flow | Graph identified by an ID and free-text name; it has no slug. |
| Flow file | YAML file `*.flow.yaml`. `flow create -f` and `flow update -f` compile it into the JSON the API stores. `--json` sends a JSON file unchanged. The API does not store the YAML. |
| Monitor | Recurring execution configuration selecting flows by tags or explicit IDs, on a cron or interval cadence. It is the API's flow schedule: the `/monitors` paths keep the `FlowSchedule` operation names. |
| Health policy | The `health_policy` of a monitor (`confirmation_runs`, `recovery_runs`, `freshness_seconds`). A monitor with one runs on an interval of 60 to 86400 seconds, measures health from its scheduled runs and can be bound to a status page. Diagnostic runs never confirm health. A probe was this concept under another name and no longer exists. |
| Flow history | Undo list of a flow's earlier states (`flow history`). Each entry is a version: a snapshot that is never changed. A save stores the state it replaces when the newest version is at least 10 minutes old; a restore always stores it; a flow keeps 30. Launches and monitors run the flow as it is now, never a version. There is no publish step. |
| Flow role | `test` (default) or `function`; set with `flow role <flow-id> --set`. |
| Function flow | Flow with role `function`: a reusable parameterized flow (`input` and `output` contract nodes) that other flows call through a module node or callers invoke directly over HTTP / MCP. Monitors skip it when their tags match unless the monitor sets `ignore_modules` to false. `flow run --tag` runs it unless `--ignore-modules` is passed. |
| Collection | API request grouping identified by an ID and name. |
| Spec | OpenAPI document stored in Echopoint, addressed by a unique slug with a separate title. |
| Cloud | Echopoint operates the execution runner. |
| Self-hosted | Customer operates a long-lived runner. |
| Ephemeral | Caller operates a short-lived runner; `flow run` embeds this mode locally. |
| Launch | `flow launch` asks the API to execute; it is distinct from local `flow run`. |
| Step run | One `postgres` or `redis` step of a saved flow run on its own (`step run`): a flow execution with a one-step snapshot, outside the flow's run list, analytics and monitors. Its writes mode is `none`, `rollback` (run, then roll back; the result shows `rolled_back`) or `commit` (kept). |
| Analytics window | `24h`, `7d` or `30d` lookback of execution analytics; a run counts in the window its completion time falls in. |
| Measured run | Finished run whose runner recorded its HTTP call count; analytics call totals cover measured runs only. |
| Endpoint | Analytics grouping of HTTP calls by method, host and unresolved path template, such as `/users/{{userId}}`. |
| Chaos | `echopoint chaos stripe`: captures Stripe test events and delivers them to a loopback app with faults. It works offline; nothing is sent to Echopoint unless you pass `--upload`. |
| Window | The events one chaos run captures: it closes after 1 s without an event or 10 s, at most 50. |
| Schedule | One fault pattern a chaos run delivers the window with: `baseline`, `duplicate`, `reorder`, `burst` or `stale_signature`. `--schedule` picks the set: `default` (burst, duplicate, stale_signature), `baseline` or `reorder`; a window is the first delivery of one set only. |
| Finding | What a chaos schedule reports: `none`, `status_failed`, `accepts_stale_signature` or `check_failed`. |
| Seed | The integer that fixes the chaos reorder shuffle (`--schedule reorder`); always uploaded, printed for a reorder run; `--seed` reruns it. |
| Action version | Floating Action contract tag such as `v1`; independent from the CLI's semantic release version. |

[Command conventions](docs/development/command-conventions.md) own help/argument vocabulary. [Integration contracts](docs/technical/integration-contracts.md) own cross-repository compatibility.
