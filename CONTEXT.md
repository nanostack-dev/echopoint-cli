# Domain context

| Term | Meaning |
| --- | --- |
| Profile | Local API target and credentials selection; distinct from an environment. |
| Organization | Tenant scope selected for API operations; `--org` is the visible flag. |
| Environment | Named overlay of variables, one entry of the organization's catalog (Echopoint ADR-0043). A shared environment is seen by every workspace; a workspace environment by its workspace only. A name is unique in the organization. |
| Flow | Graph identified by an ID and free-text name; it has no slug. |
| Flow file | YAML file `*.flow.yaml`. `flow create -f` and `flow update -f` compile it into the JSON the API stores. `--json` sends a JSON file unchanged. The API does not store the YAML. |
| Monitor | Recurring execution configuration selecting tests by tags or explicit IDs, on a cron or interval cadence. It is the API's flow schedule: the `/monitors` paths keep the `FlowSchedule` operation names. |
| Health policy | The `health_policy` of a monitor (`confirmation_runs`, `recovery_runs`, `freshness_seconds`). A monitor with one runs on an interval of 60 to 86400 seconds, measures health from its scheduled runs and can be bound to a status page. Diagnostic runs never confirm health. A probe was this concept under another name and no longer exists. |
| Flow history | Undo list of a flow's earlier states (`flow history`). Each entry is a version: a snapshot that is never changed. A save stores the state it replaces when the newest version is at least 10 minutes old; a restore always stores it; a flow keeps 30. Launches and monitors run the flow as it is now, never a version. There is no publish step. |
| Flow role | What a flow is for: `test` (default), `function` or `automation`; set with `flow role <flow-id> --set`. Only a test is picked by a tag, only a function is called by a module node. |
| Function flow | Flow with role `function`: a reusable parameterized flow (`input` and `output` contract nodes) that other flows call through a module node or callers invoke directly over HTTP / MCP. |
| Automation | Flow with role `automation`: it does work, such as a deploy, when an event or a person starts it. Only an automation has `event` and `run_tests` nodes. |
| Test grant | Permission of a workspace for another one to run its tests from a Run tests step (`workspace test-grant`). |
| Collection | API request grouping identified by an ID and name. |
| Spec | OpenAPI document stored in Echopoint, addressed by a unique slug with a separate title. |
| Cloud | Echopoint operates the execution runner. |
| Self-hosted | Customer operates a long-lived runner. |
| Ephemeral | Caller operates a short-lived runner; `flow run` embeds this mode locally. |
| File run | `flow run -f`: the embedded runner runs a flow file from disk on this machine, without an account, a launch or a stored execution. It is not an Ephemeral run, because Echopoint never knows about it. |
| Unrecorded run | `flow run` of a stored flow with `--no-record` or a replaced value: an Ephemeral run whose result stays on this machine and that Echopoint deletes when it ends. |
| Replaced value | A value of this machine that a run uses in place of the one of the environment, from a flag, a variable, a file or `.echopoint/local.yaml`. |
| Artifacts | Files that a file run or an unrecorded run keeps on disk with `--artifacts`: the masked result, and the pictures, the videos and the downloads of its browser steps. |
| Launch | `flow launch` asks the API to execute; it is distinct from local `flow run`. |
| Step run | One `postgres` or `redis` step of a saved flow run on its own (`step run`): a flow execution with a one-step snapshot, outside the flow's run list, analytics and monitors. Its writes mode is `none`, `rollback` (run, then roll back; the result shows `rolled_back`) or `commit` (kept). |
| Analytics window | `24h`, `7d` or `30d` lookback of execution analytics; a run counts in the window its completion time falls in. |
| Measured run | Finished run whose runner recorded its HTTP call count; analytics call totals cover measured runs only. |
| Endpoint | Analytics grouping of HTTP calls by method, host and unresolved path template, such as `/users/{{userId}}`. |
| Action version | Floating Action contract tag such as `v1`; independent from the CLI's semantic release version. |

[Command conventions](docs/development/command-conventions.md) own help/argument vocabulary. [Integration contracts](docs/technical/integration-contracts.md) own cross-repository compatibility.
