# Flow Management

The Echopoint CLI provides comprehensive commands for managing flows, including granular control over nodes, outputs, assertions, and edges.

`echopoint flow` is the command; `echopoint flows` is a permanent alias, so both spellings work everywhere below.

## Overview

Flows are the core of Echopoint - they define automated sequences of API requests with data extraction and validation. The CLI supports both bulk operations (create/update from JSON) and granular incremental modifications.

Every command that takes a flow takes it as `<flow-id>`: the flow's id, which `flow list` shows in its ID column and Tab completes. Anything that is not an id fails before any request with `"x" is not a flow id; list the flows with: echopoint flow list`. Flow ids, folders, executions, collections, environments and profiles complete with Tab (see [Completion](../README.md#completion)).

## Basic Commands

### List Flows
The table has NAME, ID, ROLE and UPDATED columns.
```bash
echopoint flow list
echopoint flow list -o json
echopoint flow list --limit 50

# page by cursor: -o json carries next_cursor, the table hints it on stderr
echopoint flow list --limit 50 -o json
echopoint flow list --limit 50 --cursor <next_cursor> -o json

# every flow, following next_cursor to the end
echopoint flow list --all -o json

# scope the listing to one branch of the folder tree
echopoint flow list --folder "Anchor/Identity"
echopoint flow list --uncategorized
```

Listings in the CLI page by cursor (`--limit`, `--cursor`, `--all`; `--offset` still skips by count but cannot be combined with `--cursor`). `flow list -o json` prints `{count, items, next_cursor, total}` with the search's slim rows, which carry no `flow_definition`; see [cursor-paginated listings](technical/pagination.md).

### View a Flow
```bash
# a summary: name, id, role, version, dates, node and edge counts
echopoint flow view <flow-id>

# the whole flow, definition included
echopoint flow view <flow-id> -o json
echopoint flow view <flow-id> -o yaml
```
`get` and `show` are aliases of `view`.

### Read a flow's history

```bash
echopoint --org <organization-id> flow history list <flow-id> --limit 20 -o json
echopoint --org <organization-id> flow history list <flow-id> --cursor <next_cursor>
echopoint --org <organization-id> flow history view <flow-id> <version-id> -o json
```

Every launch, monitor and gate runs the flow as it is now: there is no publish
step. The history is an undo list. A save stores the state it replaces when the
newest version is at least 10 minutes old, and a restore always stores it. A
flow keeps its 30 newest versions. Restore a version in the app's History panel.

History reads include the definition and assertions, and default to JSON so
nested fields are preserved. `get` and `show` alias `view`.

`flow publish` and `flow version` were removed in v6.0.0: publishing no longer
changes what runs.

### Create a Flow
Pass exactly one of `--name` and `-f`:
```bash
# an empty flow, to build with `flow node add`
echopoint flow create --name "Checkout smoke"

# a flow file. The CLI compiles it and sends the JSON the API stores.
echopoint flow create -f flows/anchor/login.flow.yaml --root flows

# a CreateFlowRequest JSON file, sent unchanged
echopoint flow create -f flow-definition.json --json
```

### Compile a flow file

`flow create -f` and `flow update -f` compile a flow file and send the JSON. `flow compile` does the same compile and prints the JSON. It does not call the API. The API stores the JSON. Pass `--json` to create or update only when the file is already that JSON.

```bash
echopoint flow compile -f flows
echopoint flow compile -f flows/anchor/login.flow.yaml --root flows
echopoint flow compile -f flows --check
echopoint flow create -f flows/anchor/login.flow.yaml --root flows
echopoint flow update <flow-id> -f flows/anchor/login.flow.yaml --root flows
```

`--check` prints problems and no JSON. A warning still compiles. For a flow that uses an integration, `--check` also reads the workspace catalog to check the operation outputs other nodes read. `-o yaml` prints the same document with the JSON key names.

A file is named `*.flow.yaml`. One file is one flow: a file with a second YAML document (`---`) is refused. Nodes are a mapping keyed by the node id, and `next` / `on_failure` name the nodes they run, so the file has no edges array. `steps` is the same graph written as a list: each step runs after the one before it, unless the step sets `next` or is a branch.

```yaml
name: "echopoint: organization member role"
role: test
tags: [echopoint]
nodes:
  login:
    module: anchor/login
    inputs:
      email: "{{email}}"
      password: "{{password}}"
    next: member
  member:
    request:
      method: GET
      url: "{{echopointUrl}}/organizations/{{echopointOrgId}}/members"
      headers:
        Authorization: "Bearer {{login.accessToken}}"
    expect: "status: 200"
```

`module: anchor/login` is the file `anchor/login.flow.yaml` under `--root`. Compile that module, create it, and set its `id` to the flow id the API returned. The caller then compiles to a module node whose `flow_id` is that id. Outputs are inferred from the outputs the module declares. A module addressed by a flow id instead of a file has no file to read, so its outputs are written out: `accessToken: request.accessToken`.

```yaml
name: "anchor: login (reusable)"
role: function
id: eac266b3-2f3f-41b4-b061-f63b92b7b80e
inputs: [email, password]
nodes:
  request:
    request:
      method: POST
      url: "{{nanostackBaseUrl}}/v1/auth/login"
      body:
        email: "{{email}}"
        password: "{{password}}"
    outputs:
      accessToken:
        path: $.accessToken
        secret: true
      refreshToken: $.refreshToken
    expect:
      status: 200
```

A `request` node sends a string `body` as it is and any other body as JSON. `body_encoding: form` sends a mapping body as `application/x-www-form-urlencoded` with bracket nesting (`metadata[plan]=pro`), encoded after templates resolve, for example an OAuth token request; `form` is the only value. A form body needs a runner that declares `form_body`, as the CLI's embedded runner does. A flow file the API decompiles carries `body_encoding` for such a node; a CLI built on flowdsl older than v0.6.0 (echopoint-runner v0.114.0) refuses that file.

A `request` or `sse` node takes `follow_redirects: true` to follow a redirect. Without it the redirect is the result ([Redirects](#redirects)).

`tags` follow the API's rule: each tag is trimmed and lowercased, then must be 1 to 20 characters matching `[a-z0-9][a-z0-9._:/-]*`, and a flow has at most 32 distinct tags. Compile refuses a tag that a save would refuse, and a `next` or `on_failure` chain that leads back to a node it started from (a cycle).

`expect: "status: 200"` and a `status` mapping are the same check. A list holds several checks: `["status: 200", "$.id not_empty"]`. The other checks are `$.path <operator> [value]`, `header:<name>`, `query:<name>`, `html:<selector>[@attribute]`, `regex:<pattern>`, `body`, and `status <operator> [value]`. `between` takes two values, `$.n between 1 5` or `status between 200 299`, and compiles to `operator_data.value` as a `[low, high]` pair. That is the pair the runner reads.

An output is `$.path`, `header:<name>`, `html:<selector>[@attribute]`, `regex:<pattern>`, `body`, or `status`. `status` captures the HTTP status code. `html` reads an HTML body (or an email's HTML) with a CSS selector, the element text or its attribute; the mapping form `{html: a, attribute: href, all: true}` returns every match. `regex` returns the first match in the body (or an email's text), group 1 when the pattern has a group; the mapping form takes `group`. Add `secret: true` beside `path`, `header`, `html`, `regex` or `status: true` when the value must be masked.

A node has exactly one kind: `request`, `module`, `integration`, `delay`, `set`, `assert`, `branch`, `poll`, `loop`, `webhook_wait`, `email_wait`, `sse`, `input`, or `output`. `delay: 1000` waits that many milliseconds. `set` writes variables, and those names are its outputs. A branch names a `target` node per case and a `default`; compile adds the success edges. `folder` is a folder id. A folder path is a warning and is left unset, because the API wants the id.

`input` and `output` are contract nodes allowed only on `role: function` flows (`flowdsl` v0.8.0). `role: module` and `role: standalone` in older `*.flow.yaml` files fail compile; migrate them to `function` or `test` ([roles](#flow-role)).

```yaml
name: "tenant: provision"
role: function
nodes:
  input:
    input:
      properties:
        email: { type: string, description: "Owner email" }
        plan: { type: string, default: "pro" }
      required: [email]
    next: create
  create:
    request:
      method: POST
      url: "{{apiUrl}}/tenants"
      body:
        email: "{{input.email}}"
        plan: "{{input.plan}}"
    outputs:
      id: $.id
    expect: "status: 201"
    next: output
  output:
    output:
      properties:
        tenant_id: { type: string, value: "{{create.id}}" }
```

An `integration` node uses an operation or an event of a connected integration (see `echopoint integration items <id>`). It sets `id` and exactly one of `operation` and `event`. An operation node calls the operation with its `inputs`; it compiles to a `request` node, and launch fills the method, URL, headers and body from the integration, so the node sets none of them. An event node waits for the integration's webhook; it compiles to a `webhook_wait` node, takes no inputs and no status check, and checks the event payload with `expect`. Both take `timeout_ms`; an event node also takes `settle_ms`. `flow create -f` and `flow update -f` check each integration node against the workspace catalog: the integration and item must exist, the item must not be refused, and the operation must take every input. `flow compile` works offline, so it prints the operation node with an empty method and URL.

```yaml
name: "stripe: customer created"
nodes:
  customer:
    integration:
      id: stripe
      operation: customer.create
      inputs:
        email: garbage+stripe@nanostack.dev
    expect: "status: 200"
    next: created
  created:
    integration:
      id: stripe
      event: customer.created
      timeout_ms: 60000
    expect: "$.data.object.id equals {{customer.id}}"
```

An operation node provides the outputs its catalog operation lists: `echopoint integration items stripe --search customer.create -o json` lists each output's name and path. Declare `outputs` only to read a value the catalog does not list, as on a `request` node. A node whose `expect` accepts no 2xx status, such as `status: 402` for a declined card, gets no catalog outputs, because the error body does not have them. `flow create` and `flow compile --check` both read the workspace catalog and reject a reference to an output that neither the catalog nor the file declares, so `--check` needs you signed in for a flow that uses an integration. An event node provides the same outputs as a `webhook_wait` node.

All runs of a connection share its capture webhook, for every integration, so a concurrent run's event of the same type can arrive first. An event node's checks select the delivery: launch adds them to every `expect` group, and a delivery that fails them is skipped while the wait keeps listening. Give every event node a check on a value this run created, such as `$.data.object.id equals {{customer.id}}` above. A check on a literal or an environment value also matches another run's event, so `flow compile` and `flow create -f` print a warning for an event node that has no check on another node's output, a loop variable or a flow input.

`{{node.output}}` must name a node in the same graph and an output that node declares. A longer path walks into that value, the same way the runner does: `{{list.items.0.id}}` is valid when `list` declares `items`. `{{var}}` with no dot is an initial input. `{{webhook.url}}` and `{{webhook.requests_url}}` are provided when a flow waits for a webhook and no node is named `webhook`. `{{inbox.address}}`, `{{inbox.local}}`, `{{inbox.domain}}` and `{{inbox.messages_url}}` are provided when a flow waits for an email and no node is named `inbox`. An `sse` node always provides `events`, `count`, and `last`. An `sse` node with checks fails when no event arrives; set `allow_no_events: true` on it to accept an empty stream. A `webhook_wait` node always provides `id`, `method`, `headers`, `query`, `body`, and `received_at`. An `email_wait` node always provides `id`, `message_id`, `from`, `to`, `envelope_from`, `envelope_to`, `subject`, `text`, `html`, `links`, `first_link`, `code`, and `received_at`, or only `received` when it has `expect` groups.

An `email_wait` node waits for an email to the run inbox. Its `expect` checks pick the message; without a check, the first message matches. It takes `timeout_ms` (default 60000, at most 7200000, the address lifetime), `link_pattern` (a regex that keeps the links it matches), `code_pattern` (default `\b\d{6}\b`; group 1 when it has a group), and `settle_ms` and `expect` groups as a `webhook_wait` does. A quoted check target is a Go string, so a regex with a space doubles its backslashes: `'"regex:code is \\d+" not_empty'`.

```yaml
name: "acme: signup is verified by email"
nodes:
  signup:
    request:
      method: post
      url: "{{apiUrl}}/signup"
      body:
        email: "{{inbox.local}}+alice@{{inbox.domain}}"
    expect: "status: 202"
    next: verify
  verify:
    email_wait:
      timeout_ms: 120000
      link_pattern: ^https://staging\.acme\.example/verify
    expect:
      - $.subject contains Verify
      - $.envelope_to contains +alice@
    outputs:
      code:
        path: $.code
        secret: true
      button: html:a.verify@href
    next: confirm
  confirm:
    request:
      method: get
      url: "{{verify.first_link}}"
    expect: "status: 302"
```

Echopoint saves and launches such a flow. The run gets an inbox, and `{{inbox.address}}` is its address. A runner that does not declare `email_wait` (a CLI or runner older than echopoint-runner v0.108.0) is refused the run with `RUNNER_UPGRADE_REQUIRED`.

A `postgres` or `redis` node writes to a database the workspace connected for the environment, and shows what it wrote:

```yaml
name: signup stores the user
nodes:
  save:
    postgres:
      statement: INSERT INTO users (email) VALUES ({{$email}}) RETURNING id
    expect: "$.rows_affected equals 1"
    outputs:
      id: $.rows[0].id
    next: cache
  cache:
    redis:
      database: valkey
      command: SET
      args: ["user:{{save.id}}", "{{$email}}"]
    expect: "$.reply equals OK"
```

`database` names the database package (`postgres` by default for a `postgres` node, `redis` for a `redis` node). A postgres statement takes its values inline, as above, or as `$1, $2` with a `params` list, never both. The flow keeps an inline statement as written, and Echopoint binds each `{{ }}` value as a `$n` parameter at launch, so a value never becomes SQL. A value cannot sit in a quoted name, a comment, a dollar-quoted body or an `E''` string, or be part of a name; `compile --check` reports the line and column. A redis command is one fixed word, and its values go in `args`. Launch fills the connection URL and whether writes are allowed, so the file refuses `url` and `writes_allowed`. Such a flow runs only on a self-hosted runner or with `flow run`, and the runner must reach the database. A runner that does not declare `postgres_node` or `redis_node` (older than echopoint-runner v0.126.0) is refused the run with `RUNNER_UPGRADE_REQUIRED`.

The same output name on two nodes is normal: each one is `{{that-node.id}}`. A module infers one public output per name, so a repeated public name is a warning and that name is not inferred. List `outputs` on the file to choose which names a caller receives.

A JSONPath that contains a space is quoted, so a filter survives: `"$.items[?(@.name == 'a b')].id" equals 1`. A poll or loop body has `nodes` only. Compile rebuilds its edges. A name or version stored on that body is not part of the file.

A poll or loop body does not see the parent flow's node outputs: it sees its own nodes, the flow's initial inputs, and, for a loop, the current item and index (`item` and `index` unless `item_var` / `index_var` set others). The poll's own check reads the body outputs, for example `$["probe.state"] equals ready`. An `on_failure` target needs `run_when: always`, or it does not run after the failure. `flow compile` and `compile --check` only warn, because they compile on your machine, but the API refuses to save it: `flow create -f` and `flow update -f` answer 400 `FAILURE_EDGE_TARGET_NEVER_RUNS`, at the top level or in a loop or poll body. Add `run_when: always` to the target, or replace `on_failure` with `next`.

#### Run Tests from an Automation

A `run_tests` node starts test flows, waits for them and passes when every one passes. Only a file with `role: automation` can have it, at the top level and not in a loop or poll body.

```yaml
name: "shop: deploy and check"
role: automation
nodes:
  deploy:
    request:
      method: post
      url: "{{deployUrl}}"
    expect: "status: 202"
    next: check
  check:
    run_tests:
      tags: [shop, smoke]
      tag_match_mode: all
      min_tests: 2
      timeout_ms: 900000
    next: report
  report:
    request:
      method: post
      url: "{{chatUrl}}"
      body:
        text: "{{check.passed}} of {{check.total}} tests passed"
    run_when: always
```

Give `tags`, `flow_ids` or both. The other fields are `workspace_id`, `environment_key`, `runner_type` (`cloud` or `self_hosted`), `parallel` (3 by default, at most 50) and `on_failure` (`run_all` or `stop`). None of them is a template. The node gives `total`, `passed`, `failed` and `tests`, also when it fails. [`flow preview-tests`](#preview-the-tests-of-a-run-tests-step) lists what it would run.

`flow run <flow-id>` runs such a flow on this machine, and Echopoint runs its tests. `flow run -f` [refuses it](#run-a-flow-file).

#### Redirects

A `request` or `sse` step follows a redirect only with `follow_redirects: true`. With `false`, or without the field, the redirect is the result of a `request` step, with its status (such as 302) and its `Location` header; an `sse` step fails on it, because it holds no stream. An `integration` step with an `operation` takes the field too.

```yaml
nodes:
  download:
    request:
      method: GET
      url: "{{appUrl}}/files/1"
      headers: {X-Api-Key: "{{apiKey}}"}
      follow_redirects: true
    expect: "status: 200"
```

A step that follows sends its headers only to the same scheme, host and port. Any other address gets `Accept`, `Accept-Language` and `User-Agent`, never a body, and no `Referer`. A step follows at most 10 redirects and then fails with `TOO_MANY_REDIRECTS`.

> **Changed after v7.13.0.** `flow run`, `flow run -f` and the GitHub Action no longer follow a redirect by default. Set `follow_redirects: true` on each step that relied on it. The error of a check that fails on the redirect says so. CLI v7.13.0 and older keep following redirects, and send the custom headers of the step along. They also refuse a flow file with the field (`unknown field "follow_redirects"`) and a stored flow with it (`RUNNER_UPGRADE_REQUIRED`), so update the CLI before you set it. Cloud never followed; there the field needs the Cloud runner of the same release.

### Update a Flow
Pass a file, or flags; exactly one of the two.
```bash
echopoint flow update <flow-id> -f updated-flow.json
echopoint flow update <flow-id> --name "Checkout smoke test" --description "Runs after deploy"
```
Only the flags given change; the other fields stay.

With a flow file, the file replaces the name, version and graph. `tags`, `description` and `role` follow the file: a key the file leaves out keeps the stored value, and an explicit `tags: []` or `description: ""` clears it.

### Flow Role
A flow has one of three roles. Its author chooses it, and the default is `test`.

| Role | What it is for | Picked by a tag | Called by a `module` step | Special steps |
| --- | --- | --- | --- | --- |
| `test` | checks something, and passes or fails | yes | no | none |
| `function` | a building block with inputs and outputs | no | yes | `input`, `output` |
| `automation` | does work, such as a deploy, when an event or a person starts it | no | no | `event`, `run_tests` |

"Picked by a tag" is the same for a monitor, for `flow run --tag`, for the GitHub Action with `tags` and for a Run tests step. Every flow can be run by its id.

A tag leaves automations out only when Echopoint stores the role `automation`: an older Echopoint answers `test` for a flow with an `event` node, and `--tag` then runs it.

```bash
# show the role
echopoint flow role <flow-id>
echopoint flow role <flow-id> -o json

# change it; only the role is sent, every other field stays
echopoint flow role <flow-id> --set function
echopoint flow role <flow-id> --set automation

# list the flows with one role
echopoint flow list --role automation
```

A test that monitors run keeps its role until you confirm, because monitors run only tests. The error names the monitors:

```bash
echopoint flow role <flow-id> --set automation --confirm-leave-monitors
```

The monitors then stop running the flow. `flow update -f` takes the same flag, for a file whose `role` is new; an update that sends no role refuses it. A function that other flows call keeps its role, and nothing confirms that away: change the callers first.

`-o json` and `-o yaml` print `{"id": ..., "role": ...}` for both forms. An unknown role fails before any request. `flow view -o json` and `flow list -o json` carry `role`, and a `CreateFlowRequest` or `UpdateFlowRequest` file may set it.

### Run or Launch a Flow

A flow runs on **Cloud** (EchoPoint runs it), on a **Self-hosted** runner (a long-lived runner you operate), or on an **Ephemeral** runner (a short-lived runner the caller operates). Two commands start one, and they are different:

```bash
# this CLI is the Ephemeral runner: it waits, shows live progress, and exits with the result
echopoint flow run <flow-id>
echopoint flow run <flow-id> <flow-id> --parallel 2 -e dev
echopoint flow run --tag smoke -o json

# EchoPoint runs it on Cloud (or a Self-hosted runner): it prints the execution id and returns
echopoint flow launch <flow-id>
echopoint flow launch <flow-id> --runner self_hosted -e prd

# Launch a function flow with declared inputs and wait synchronously up to 30 s (RFC 7240 Prefer: wait=30)
echopoint flow launch <flow-id> --input email=alice@example.com --input-json retries=2 --wait 30 -o json
```

`flow run` exits 0 when every flow passed, 1 when a flow failed, 2 when cancelled, 3 on an API or runner error and 4 on timeout. `-o json` prints one JSON object on stdout (the GitHub Action reads it); `-o yaml` prints the same object as YAML; the default `table` prints a summary on stderr. See [Running flows in CI](github-action.md).

`flow run` does not follow a redirect unless the step sets `follow_redirects: true`. Up to v7.13.0 it always followed ([Redirects](#redirects)).

`flow launch` accepts `--input key=value` (string) and `--input-json key=<json>` (typed JSON) for a function flow's declared `input` parameters, plus `--wait <seconds>` (1–45) to send `Prefer: wait=N`. When the run finishes within the wait window, the API answers `200 OK` and the CLI prints the redacted `output` node values (or the full response with `-o json`/`-o yaml`); if it is still running, the API answers `202 Accepted` with the execution id.

A self-hosted run waits while no online runner has every label it needs. `flow launch` and `flow execution view` then print one line that names the labels, and `-o json`/`-o yaml` carry the API's `waiting_reason` (`code` and `runner_labels`):

```text
Waiting: no online self-hosted runner has the label this run needs: gpu
```

A run that no runner took in time fails, and both commands print the API's message after `Error:`. A waiting or failed run does not change their exit code: it is 0 when the API answers.

`--tag` runs only tests. Functions and automations with the tag are skipped, and a line on stderr says how many (`Skipped 1 automation and 2 functions with the given tags: --tag runs only tests.`); it is never in the `-o json` result. When the tags match no test, the command exits 3 and says what they match instead. The CLI reads the role of every match, at most 1000, and the safety cap of 50 (`--max-flows`) counts only the tests.

A flow given by id runs whatever its role is, so `flow run <flow-id>` of an automation does its work. The launch tells Echopoint that this is meant (`accepts_automation`); a launch by tag never does, and Echopoint then refuses an automation.

> **Changed after v8.1.0.** `flow run --tag` no longer runs functions. `--ignore-modules`, which skipped them, is still accepted and has no effect. To run a function or an automation, give its id.
>
> `flow run -f` refuses a `module` step that calls a file without `role: function`. `flow list` and `flow view` no longer print `is_automation` with `-o json` or `-o yaml`: read `role`.

`-e/--environment` overlays a named organization environment (`dev`, `prd`) on the flow's variables, on both commands.

A stored flow with a `browser` step runs with `flow run` too, in Chromium of this machine ([which one](#chromium)). The CLI starts the browser before it claims the Job, uploads the videos that the flow asks for, and reports the [errors of the page](#errors-of-the-page). Without a browser it exits 3 with the command that installs one. The run then stays unclaimed: a retry with the same `--idempotency-key` within 10 minutes can still run it, and after that Echopoint fails it.

### Run a Stored Flow without Storing the Run

`--no-record` runs a stored flow on this computer with the values of an environment, and leaves nothing in Echopoint. With a value of your own in place of one of the environment, the same test checks the app that runs on your computer:

```bash
echopoint flow run <flow-id> -e dev --no-record
echopoint flow run <flow-id> -e dev --value appUrl=http://localhost:3000
ECHOPOINT_VALUE_appUrl=http://localhost:3000 echopoint flow run <flow-id> -e dev
echopoint flow run --tag smoke -e dev --value appUrl=http://localhost:3000 --artifacts out --video
```

The run gets everything that a launch gives: the secrets of the environment, database connections and integrations. Webhook and email steps work. **Database steps write for real** on the connected database, so a run against `dev` changes `dev`. An event of an integration arrives at the capture webhook of the workspace, which keeps it as always.

**Whose value wins**, highest first:

| | Source | Kind |
| --- | --- | --- |
| 1 | `--value name=value`, `--secret-env name=ENV_VAR` | A plain text; a secret from a variable |
| 2 | `ECHOPOINT_VALUE_<name>`, `ECHOPOINT_SECRET_<name>` | A plain text; a secret. The name is exact, upper and lower case included |
| 3 | `--values-file`, `--secrets-file` | A flat YAML or JSON map |
| 4 | `.echopoint/local.yaml` | Plain values below `values:` |
| 5 | the environment of `-e`, and the variables of the flow | As in Echopoint |

The local file is optional. The CLI looks for it in the working directory and above it, up to the root of the git repository, and takes the nearest one. It takes no secrets.

```yaml
# .echopoint/local.yaml
values:
  appUrl: http://localhost:3000
```

The file is for one computer, so put `.echopoint/local.yaml` in `.gitignore`. A file that comes with a repository would send your runs, with the secrets of the environment, to an address that its author chose. So `flow run` stops, before anything runs, when git tracks the file or its folder, when one of them is a symbolic link, or when git is missing or fails. To repair a tracked one, run `git rm --cached .echopoint/local.yaml`. Outside a git repository the file is not read, and a warning says so. Values that a team shares go in a file that you name with `--values-file`, as a flat map without `values:`.

- **A replaced value is never recorded.** Such a result says nothing about the environment, so any value of 1 to 4 implies `--no-record`. `--record` and `--idempotency-key` are for a stored run: with `--no-record` or a value of 1 or 3 they are an error at once, and with a value of 2 or 4 for a flow that reads it. Without a value and without `--no-record`, `flow run` records the run as ever.
- **It reaches functions too**, also one that has a flow variable of that name.
- **A secret stays one.** A name that is secret in the environment, or in any of the sources, shows `***` in every output. Echopoint gets the names of the replaced values and never a value. A secret of the environment that you replace stays hidden too.
- **A name has only letters, digits, dots, `_` and `-`.** Any other text stops the run before a request, and the error does not repeat it: it can be a value whose name was forgotten.
- **A name that the flow does not read** is an error for 1, because it is often a typing error, and a warning for 2 to 4, because one file serves many tests. When no value is left and no flag asks for a run without a record, the run is recorded as usual, and a warning says so. With several flows, a flag that only some of them read is a warning for the others. The CLI finds a flag that none of them reads before one runs; for that it can launch one flow and give it up at once.
- **A step reads a name as a whole**, as `{{appUrl}}` or as an input of a function. `{{input.appUrl}}` is the output of the step `input`, so replace `appUrl` and not `input.appUrl`.
- **An empty `ECHOPOINT_SECRET_<name>`** stops a flow that reads the name. For another flow it is the usual warning.
- **A name that the environment does not define** is fine when you give it.

On stderr the CLI names each replaced value with its source before the run, and says at the end `Ran on this computer. Not stored in Echopoint.` It also warns about what keeps a run on the environment although a value is replaced:

- `loginUrl still has the address that appUrl has in dev`: Echopoint does not build one value from another, so replace `loginUrl` too.
- a module step that gives its function another value for that name in its inputs. The flow sets that one, so it wins.
- An address that is written in a step itself cannot be replaced: read it from a value.

`--artifacts DIR` keeps `DIR/<flow-id>/`, with the same files as [below](#artifacts), and `--video` records each browser step that does not ask for a video itself. In a stored flow `video: false` looks like no setting, so `--video` records such a step too. Both need a run without a record. JSON, YAML and the exit codes are those of a recorded run; Echopoint does not know the `execution_id` any more.

Ctrl-C, SIGTERM and the end of `--poll-timeout` stop the flow and delete the run in Echopoint. As in a recorded run, steps with `run_when: always` get no more time then. A second Ctrl-C ends the CLI at once, and Echopoint then deletes the run by itself. A key or a git trigger of a CI job is not sent. The limit on HTTP calls and the ceiling on launches count as for every run. An Echopoint that is too old for such a run refuses the launch; the CLI says so, and nothing runs.

### Run a Flow File

`flow run -f` runs a flow file from disk on this machine: the same engine, no account, no request to Echopoint, and nothing stored there. Use it to try a flow before you store it, and to test the app of a branch on a pull request.

```bash
echopoint flow run -f e2e/open-shop.flow.yaml --value appUrl=http://localhost:3000

echopoint flow run -f e2e/open-shop.flow.yaml -f e2e/pay.flow.yaml --root e2e --parallel 2 \
  --values-file values.yaml --secret-env password=SHOP_PASSWORD \
  --artifacts out --video --poll-timeout 10m -o json
```

| Flag | Meaning |
| --- | --- |
| `-f, --file` | A `*.flow.yaml` file. Repeat it for each file. |
| `--root` | The folder that holds the functions, as for `flow compile`. The default is the folder of the file. |
| `--values-file` | A flat YAML or JSON map. A number and `true` keep their type. In a stored run each variable is text: write `"5"` to get the same. |
| `--value name=value` | One value, always text. |
| `--secrets-file` | A flat YAML or JSON map. Every value is text and secret. |
| `--secret-env name=ENV_VAR` | One secret from an environment variable. A variable that is not set or empty is an error. |
| `--artifacts DIR` | Keeps the files of the run, see [Artifacts](#artifacts). Without it nothing is written. |
| `--video` | Records each browser step. Needs `--artifacts`. |

`--parallel`, `--poll-timeout`, `--verbose` and `-o` work as for stored flows. The flags that select or launch stored flows (`--tag` and its companions, `-e`, `--idempotency-key`, `--record`, `--no-record`) are refused with `-f`. For the values of an environment, [run the stored flow](#run-a-stored-flow-without-storing-the-run).

**Values.** The file has no variables of an Echopoint environment, so give each `{{name}}` that it reads. The variables `ECHOPOINT_VALUE_<name>` and `ECHOPOINT_SECRET_<name>` and the file `.echopoint/local.yaml` count here too, in the [same order](#run-a-stored-flow-without-storing-the-run). A flag whose name no file reads is an error, and any other source a warning; an empty `ECHOPOINT_SECRET_<name>` is an error when a file reads the name. A value that the file itself reads and nobody gave stops the run before it starts. One that only a function, or the body of a loop or a poll, reads is found when that step runs. A name cannot be plain and secret in one level of that order; across levels the higher one gives the value, and it stays secret. There is no flag that takes a secret itself, because the list of processes would show it. Every output has `***` in place of a secret, so a very short one also hides the same text elsewhere.

**Functions.** A module step runs the file below `--root` with that path, or the file whose `id:` is the flow id that the step calls. A function needs an `id:` also when it is called by path; one that is not stored in Echopoint can have any new UUID. A module step that reaches a file without `role: function` is an error, as in Echopoint. An error in a file that the test does not reach does not matter. Two files with one id are an error when the test reaches them. A file with `role: function` cannot be run itself.

**Steps that are refused.** These need something that only Echopoint gives. The run stops before anything starts, exits 3, and names the file and the step, also when the step is in a function or in the body of a loop or a poll:

| Step | What it needs |
| --- | --- |
| `webhook_wait`, or a reference to `{{webhook.url}}` | The address that Echopoint makes for a run |
| `email_wait`, or a reference to `{{inbox.address}}` | The inbox of the run |
| `integration`, an operation or an event | The integration of the workspace, which a launch fills in |
| `postgres`, `redis` | The database connection of the workspace |
| `bash` | A self-hosted runner that allows it |
| `run_tests` | The tests of the workspace, which Echopoint chooses and starts |

All other steps work, also requests to the mock API of Echopoint and the `mocks` of a browser step. There is no limit on the number of HTTP calls. A redirect is followed only with `follow_redirects: true` on the step, as in a stored run ([Redirects](#redirects)).

**Exit codes** are those of `flow run`. 3 also stands for a file, a value or a browser that cannot run. All files are checked before the first one starts. When `--poll-timeout` is over the exit code is 4, and the steps with `run_when: always` still get 2 minutes to clean up. Ctrl-C exits 2 at once and stops the cleanup too, so what the test made can stay.

**JSON** has the shape of a stored run, one object for one file and `results` for several, with three more fields: `file`, `name` and `artifacts`, the paths of the saved files. `flow_id` is the `id:` of the file, or empty. `execution_id` is made on this machine; Echopoint does not know it.

#### Artifacts

```text
out/open-shop/result.json          the masked result of every step
out/open-shop/page-3-failure.jpg   <step>-<number of the browser step>-<name of the picture>
out/open-shop/page.mp4             or .gif
out/open-shop/page-download-1-receipt.pdf
                                   <step>-download-<number>-<name that the page gave>
```

The folder is the path of the file below `--root`. Only you can read the files. When the folder has the `result.json` of an earlier run, a run first removes that file and every `.jpg`, `.mp4` and `.gif` beside it. It always removes the downloads that an earlier run listed. It touches nothing else. A picture or a video that was left out is named in the summary with the reason. The summary also names the folder.

**Downloads.** A browser step keeps each file that a click with `downloads:` starts. `saved_as` in `result.json` and `artifacts` in the JSON of the run name it:

```yaml
- click: button "Receipt"
  downloads: receipt
```

- The page chooses the name, so only its letters, numbers, `-`, `_` and dots stay, at most 80 bytes and the ending. A name that is taken gets a number: no file is replaced. No file is executable, but its ending and its content are those of the page: open it with the care of any download.
- A secret in the name is left out, or the whole name is. The file is then `page-download-1`, and so it is when the step uses a secret too short to mask, when the disk refuses the name, and from the 51st download of one browser step on. `artifacts` names each of them; `result.json` has no entry for the 51st and later, nor for a step with such a short secret.
- `.echopoint-downloads` lists the downloads of the run. The next run into the folder removes the files on that list, whatever their ending, and then the list.
- A file over 64 MiB fails the step, and so do more than 256 MiB in one browser step. The error of the step says so.
- A file that could not be saved, such as on a full disk, does not fail the step. The summary names it with the reason.
- This is only for a run whose files stay on this computer. A recorded run has the name and the size of a download, never its content.

A picture covers the secrets that the page shows. **A video covers nothing**: with `--video` it shows everything that the page shows, secrets too. **A download is kept as it is**: a secret that stands in the file is not masked. Think of both before a CI job uploads the folder. A browser step that sets `video` itself keeps its own setting, and `video: false` keeps it out. Pictures, videos and downloads come only from browser steps at the top of the file, not from those in a loop, a poll or a function.

#### Errors of the Page

A page can look right while one of its scripts has failed. With `fail_on_page_errors`, a browser step fails when a page has an error that no script has caught, or a rejected promise that nobody handles. It is off by default. Turn it on for an app that is yours:

```yaml
nodes:
  pay:
    browser:
      base_url: "{{appUrl}}"
      fail_on_page_errors: true        # or the errors that are expected:
      # fail_on_page_errors:
      #   allow:
      #     - "TypeError: x is null"    # the whole error, with its kind in front
      #     - {contains: was not hydrated}
      #     - {matches: '^ChunkLoadError: Loading chunk \d+ failed'}
      steps:
        - goto: /
        - click: button "Pay"
        - expect: heading "Paid"
```

`allow` needs at least one entry, and an entry can read a `{{name}}`. An error counts for the step that runs when it comes, so end the list with an `expect`. The run exits 1, and the summary names the error, its place and what called it:

```text
✗ Flow e2e/pay.flow.yaml: failed (513ms)
  Error: step 2 (click button "Pay"): an uncaught error in the page: TypeError: Cannot read properties of null (reading 'sum') (http://localhost:3000/app.js:2:15)
when it is expected, add it to allow in fail_on_page_errors
  Node Pay for the tea (pay) failed: ...
    Page error in step 2: TypeError: Cannot read properties of null (reading 'sum')
      at total (http://localhost:3000/app.js:2:15)
      at pay.onclick (http://localhost:3000/app.js:4:50)
```

The summary shows the first 3 errors with 5 callers each. `-o json` has them all in `page_errors` of the node, at most 50, and the first 10 have a `stack`. `step` counts from 0 there, as in `result.json`, so it is one less than in the messages:

```json
{"node_id": "pay", "status": "failed", "page_errors": [{"step": 1, "message": "TypeError: Cannot read properties of null (reading 'sum')", "times": 1, "url": "http://localhost:3000/app.js", "line": 2, "column": 15, "stack": "TypeError: ...\n    at total (http://localhost:3000/app.js:2:15)"}]}
```

A step that fails for a reason of its own, such as an `expect`, has both in its message and the same list: the error of the page is often the cause. In a loop, a poll or a function there is only the message.

#### Sign In Once

Each browser step starts with an empty browser. A step with `keep_session: true` hands what makes its browser signed in, the cookies and the local storage, to other browser steps as the secret output `session`:

```yaml
nodes:
  sign-in:
    browser:
      base_url: "{{appUrl}}"
      keep_session: true
      steps:
        - goto: /sign-in
        - fill: textbox "Password"
          value: "{{password}}"
        - click: button "Sign in"
        - expect: heading "Orders"     # only a signed-in person sees it
    next: [orders, profile]
  orders:
    browser:
      base_url: "{{appUrl}}"
      session: "{{sign-in.session}}"
      steps:
        - goto: /orders
        - expect: heading "Orders"
  profile:
    browser:
      base_url: "{{appUrl}}"
      session: "{{sign-in.session}}"
      steps:
        - goto: /profile
        - expect: heading "Ada"
```

The sign-in can be a function that several files call, which returns `session` with `secret: true`. The tokens of a session are `***` in every output, and the pictures cover them. The step that keeps the session leaves no pictures, so let it only sign in.

The steps `go: back` and `go: forward` move in the history of the page, like the buttons of a browser.

#### Chromium

The CLI starts a browser only when a flow has a browser step, and takes the first of these: the program in `SALTIMBANQUE_CHROMIUM`, the build that saltimbanque installed, a Chromium or Chrome of the machine. `--verbose` prints its version. When there is none, the error has the exact command that installs the tested build, which needs Go:

```bash
go run github.com/nanostack-dev/saltimbanque/cmd/saltimbanque@v0.4.0 install
```

A page can reach `localhost` and private addresses, as a request step can. The code is [flow_run_file.go](../internal/commands/flow_run_file.go) and [internal/localflow](../internal/localflow/doc.go).

### Run One Step

`step run` runs one `postgres` or `redis` step of a saved flow on its own, with this CLI as the Ephemeral runner. It posts the step run (`runFlowStep`, `runner_type=ephemeral`), claims the Job like `flow run`, waits, and prints the step's result. The flow's environment, variables and database connection apply, and the database is reached from this machine. A step run is not in the flow's run list, analytics or monitors.

```bash
echopoint step run <flow-id> create_user
echopoint step run <flow-id> find_user --env dev --value signup.email=ada@example.com
echopoint step run <flow-id> charge --value order.total=1200 --secret-value login.token=... --writes rollback -o json
echopoint step run <flow-id> seed --writes commit --yes
```

- `--value node.output=value` gives the output of an upstream step the step reads (the key splits at the first `.`, the value at the first `=`). A value is JSON when it parses as JSON (`42`, `true`, `{"a":1}`, `"text"`) and a string otherwise. `--secret-value` takes the same shape, always as a string; the result masks it. Both repeat.
- `--env` (alias of `-e/--environment`) names the environment; the flow's target environment is the default.
- `--writes none|rollback|commit` guards the database: `none` refuses a write, `rollback` runs a postgres statement in a transaction that is always rolled back and shows the rows with `rolled_back: true`, `commit` keeps the writes. A redis step refuses `rollback`. Without the flag the API picks `rollback` for a postgres step on a connection that allows writes, and `none` otherwise. Rollback needs a runner declaring `postgres_rollback`; the embedded runner does since runner v0.131.0.
- `--writes commit` cannot be undone, so it asks `Run step <node> of flow <id> and keep its writes? [y/N]` on a terminal; `-y/--yes` skips the question, and without a terminal the command refuses without it.

The result carries `status`, `success`, `error_message`, `assertions`, `output` (`rows`, `rows_affected`, `rows_truncated`, `command`, `rolled_back` for postgres; `reply` for redis) and `outputs` (the step's declared outputs). `table` (the default) prints it as text on stdout; `-o json` and `-o yaml` print the object. Exit codes: 0 passed, 1 the step failed, 2 cancelled or the confirmation declined, 3 an API, runner or request error, 4 timeout.

The API refuses a request before running anything: 400 `STEP_RUN_INPUT_MISSING` names the references that need a `--value`, 400 `STEP_RUN_INPUT_CONFLICT` a key that a flow variable already supplies, 400 `STEP_RUN_UNSUPPORTED_NODE` a step that is not postgres or redis, 409 `DATABASE_WRITES_NOT_ALLOWED` a `rollback` or `commit` on a connection whose writes are off, and 429 `STEP_RUN_RATE_LIMITED` the eleventh step run in a minute (the message gives `retry_after_seconds`). All exit 3. The code is [step_run.go](../internal/commands/step_run.go).

### Executions
```bash
echopoint flow execution list <flow-id>
echopoint flow execution list <flow-id> --limit 100 --cursor <next_cursor> -o json
echopoint flow execution view <flow-id> <execution-id>
echopoint flow execution view <flow-id> <execution-id> -o json
echopoint flow execution tests <flow-id> <execution-id>
echopoint flow execution tests <flow-id> <execution-id> -o json
```
`execution list` is newest first and pages like `flow list`.
`get` is an alias of `view`.
`execution tests` lists the tests that the Run tests steps of a run started, with the status and the execution of each one, and the run that started this one when a Run tests step did. `-o json` prints `batches`, one per step, and `started_by`.

### Preview the tests of a Run tests step
```bash
echopoint flow preview-tests <flow-id> -f step.yaml
echo '{"tags":["checkout"]}' | echopoint flow preview-tests <flow-id> -f - -o json
```

```yaml
# step.yaml: what the run_tests node has under data
tags: [checkout]
tag_match_mode: any
min_tests: 2
```

It lists the tests the step would run now, and starts nothing. The step does not have to be saved in the flow. When the step would start nothing, the command says why, `-o json` carries it as `refusal` (`code` and `message`), and the exit code is still 0. An unknown or badly typed setting fails before any request.

### Tag Flows
Add or remove tags on flows. Select flows by ID, or by a search filter (the same
search that backs the list). A filter is required for search selection — tagging
every flow in the org is intentionally not supported.
```bash
# tag specific flows
echopoint flow tag <flow-id> <flow-id> --add anchor

# tag every flow matched by a search filter
echopoint flow tag --query anchor --add anchor
echopoint flow tag --match-tag staging --match-mode any --add anchor

# remove a tag
echopoint flow tag <flow-id> --remove deprecated
```
Tags are merged with each flow's existing tags; no other fields change. Tags are
lowercased and de-duplicated server-side.

### Delete Flow
```bash
echopoint flow delete <flow-id>
```

The rule: **deleting a whole resource asks; editing part of one does not.** `flow delete` asks, while removing one node, edge, assertion or output, or unsetting one variable, does not. On a terminal, `Delete flow <id>? [y/N]` is asked on stderr and anything but `y` or `yes` cancels with exit code 2. Without a terminal (a script, CI) they refuse unless `--yes` (`-y`) is given: `pass --yes to delete flow <id> without a prompt`.
```bash
echopoint flow delete <flow-id> --yes
```
The same holds for `flow env delete`, `collection delete`, `flow folder delete`, `org env delete`, `org env environments delete`, `workspace env environments delete`, `profile delete`, `config reset` and `status-page unpublish`.

---

## Folders

Flows live in a folder tree — the same tree the Flow Library renders. Folders are
addressed either by id or by a `/`-separated path of folder names from the root,
matched case-insensitively:

```bash
# show the tree with a flow count per folder
echopoint flow folder list

# create a folder; every missing segment of the path is created, so re-running is safe
echopoint flow folder create "Anchor"
echopoint flow folder create "Anchor/Identity/Roles"
echopoint flow folder create "Identity" --parent Anchor

# rename, and reparent (--to root moves it back to the top level)
echopoint flow folder rename "Anchor/Identity" "Identity & Access"
echopoint flow folder move "Identity" --to "Anchor"
echopoint flow folder move "Anchor/Identity" --to root
```

### Move Flows Between Folders

Select flows by ID, or by a search filter — with a filter every matching flow
moves, not just the first page. As with tagging, a filter is required for search
selection; moving every flow in the org is intentionally not supported.

```bash
# move specific flows
echopoint flow move <flow-id> <flow-id> --to "Anchor/Identity"

# move every flow carrying a tag, creating the destination path if needed
echopoint flow move --match-tag anchor --to "Anchor" --create

# pull flows back out of every folder
echopoint flow move <flow-id> --to uncategorized
```

The move runs as one server-side transaction and serializes on the
per-organization folder-tree lock, so a concurrent tree change returns `409`.

### Delete a Folder

```bash
# the folder and its descendants go away; the flows inside become uncategorized
echopoint flow folder delete "Anchor/Identity"

# also delete every flow in the subtree, with its execution history (irreversible)
echopoint flow folder delete "Anchor/Identity" --delete-flows --yes
```

Both ask first, like every destructive command; the prompt of `--delete-flows` says
that the flows go too. Without a terminal, pass `--yes`.

---

## Granular Node Management

Build flows incrementally by adding, updating, and removing individual nodes.

### Add Node

**Request Node:**
```bash
echopoint flow node add <flow-id> \
  --type request \
  --name "API Call" \
  --method POST \
  --url "https://api.example.com/endpoint" \
  --headers '{"Content-Type": "application/json", "Authorization": "Bearer token"}' \
  --body '{"key": "value"}'
```

**Delay Node:**
```bash
echopoint flow node add <flow-id> \
  --type delay \
  --name "Wait 5 seconds" \
  --duration 5000
```

**Flags:**
- `--type` (required): Node type - `request` or `delay`
- `--name` (required): Display name for the node
- `--method`: HTTP method for request nodes (GET, POST, PUT, PATCH, DELETE)
- `--url`: Request URL for request nodes
- `--headers`: JSON object of HTTP headers
- `--body`: Request body string
- `--duration`: Delay duration in milliseconds for delay nodes

### Remove Node
```bash
echopoint flow node remove <flow-id> <node-id>
```
Removes a node and all connected edges automatically. Removal and edge endpoint
lookup recognize all schema node types, including branch, loop, poll, SSE and
webhook-wait nodes, and preserve the other nodes in a mixed flow.

### Update Node
```bash
echopoint flow node update <flow-id> <node-id> \
  --name "New Name" \
  --method PUT \
  --url "https://api.example.com/new-endpoint"
```

**Flags:**
- `--name`: New display name
- `--method`: New HTTP method (request nodes only)
- `--url`: New URL (request nodes only)

Incremental `node update` supports request, delay and module nodes. Other existing
types return an explicit unsupported-editing error; use a complete flow definition
with `flow update -f` to edit them. Graph edits and flow-variable requests use the
command's cancellation context, including the read and save stages of an edit.

---

## Output Management

Extract data from node responses for use in downstream nodes.

### Add Output

**JSONPath Extractor:**
```bash
echopoint flow node output add <flow-id> <node-id> \
  --name "token" \
  --extractor json_path \
  --path "$.accessToken"
```

**Status Code Extractor:**
```bash
echopoint flow node output add <flow-id> <node-id> \
  --name "status" \
  --extractor status_code
```

**Body Extractor:**
```bash
echopoint flow node output add <flow-id> <node-id> \
  --name "response" \
  --extractor body
```

**Header Extractor:**
```bash
echopoint flow node output add <flow-id> <node-id> \
  --name "contentType" \
  --extractor header \
  --header-name "Content-Type"
```

**Secret output** (a credential or token the flow obtains during the run):
```bash
echopoint flow node output add <flow-id> <node-id> \
  --name "jwt" \
  --extractor json_path \
  --path "$.jwt" \
  --secret
```
From the moment the node extracts it, the value is replaced by `***` in every execution result, progress event and error, including module outputs and the inputs of later nodes. Those nodes still send the real value. Matching is by text, so flag only credentials and tokens: a short or common value is replaced everywhere it appears. A runner older than v0.77.0 ignores the flag.

**Flags:**
- `--name` (required): Output name for referencing in other nodes
- `--extractor` (required): Type - `json_path`, `status_code`, `body`, or `header`
- `--path`: JSONPath expression (for json_path extractor)
- `--header-name`: Header name (for header extractor)
- `--secret`: Replace the extracted value with *** in results and events

### Remove Output
```bash
echopoint flow node output remove <flow-id> <node-id> <output-name>
```

### Using Outputs in Other Nodes

Reference outputs using the template syntax:
```json
{
  "Authorization": "Bearer {{<node-id>.outputs.<output-name>}}"
}
```

Example:
```bash
# Node 1 extracts token
echopoint flow node output add <flow-id> <node1-id> --name "token" --extractor json_path --path "$.token"

# Node 2 uses the token in headers
echopoint flow node add <flow-id> --type request --name "Authenticated Request" \
  --method GET \
  --url "https://api.example.com/protected" \
  --headers "{\"Authorization\": \"Bearer {{<node1-id>.outputs.token}}\"}"
```

---

## Assertion Management

Add validation assertions to ensure responses meet expectations.

### Add Assertion

**Status Code Assertion:**
```bash
echopoint flow node assertion add <flow-id> <node-id> \
  --extractor status_code \
  --operator equals \
  --value "200"
```

**JSONPath Assertion:**
```bash
echopoint flow node assertion add <flow-id> <node-id> \
  --extractor json_path \
  --path "$.status" \
  --operator equals \
  --value "success"
```

**Body Contains Assertion:**
```bash
echopoint flow node assertion add <flow-id> <node-id> \
  --extractor body \
  --operator contains \
  --value "expected text"
```

**Flags:**
- `--extractor` (required): Type - `status_code`, `json_path`, `body`, `header`, or `query_param` (webhook waits only)
- `--path`: Path for json_path extractor
- `--header-name`: Header name for the header extractor
- `--param-name`: Query param name for the query_param extractor
- `--operator` (required): Comparison operator
- `--value`: Expected value for comparison

**Available Operators:**
- `equals` - Exact match
- `not_equals` - Not equal
- `contains` - Contains substring
- `not_contains` - Does not contain
- `greater_than` - Numeric greater than
- `less_than` - Numeric less than
- `greater_than_or_equal` - Numeric >=
- `less_than_or_equal` - Numeric <=
- `empty` - Empty value
- `not_empty` - Non-empty value
- `starts_with` - Starts with prefix
- `ends_with` - Ends with suffix
- `regex` - Matches regex pattern

### Remove Assertion
```bash
echopoint flow node assertion remove <flow-id> <node-id> <index>
```

View assertions with `echopoint flow view <flow-id> -o json` to find the index.

---

## Webhook Waits and Expected Events

A webhook wait reads the requests a run's own webhook received. Launch injects its
URL as `{{webhook.url}}`: point the system under test at it (for example as a
product's event endpoint), then check what arrived.

Use one wait at the end of the flow as its final check. It expects a set of named
events and reports a verdict for each:

```bash
# The final check runs even when a trigger branch failed
echopoint flow node add <flow-id> --id events --type webhook_wait \
  --name "Every invitation event" --timeout 30000 --settle 3000 \
  --run-when always --after update-invite --after resend-invite

# One expected event per effect, tied to its resource with a template
echopoint flow node expect add <flow-id> events --name "Role changed" --once \
  --match '$.type equals organization.invitation.updated' \
  --match '$.data.invitation_id equals {{invite-member.id}}'

echopoint flow node expect add <flow-id> events --name "Resent with a new token" \
  --match '$.type equals organization.invitation.updated' \
  --match '$.data.invitation_id equals {{invite-resend.id}}'

# An event that must not happen
echopoint flow node expect add <flow-id> events --name "No accept after withdrawal" --never \
  --match '$.type equals organization.invitation.accepted' \
  --match '$.data.invitation_id equals {{invite-withdraw.id}}'

# Checks every event must pass
echopoint flow node assertion add <flow-id> events --extractor header \
  --header-name webhook-signature --operator starts_with --value "v1,"
```

How it judges:

- A `--match` is `<target> <operator> [value]`. The target is a JSONPath into the
  body (`$.type`), a header (`header:webhook-signature`), a query param (`query:q`), or the whole `body`.
  Values resolve `{{node.output}}` templates.
- An event satisfies an expected event when it passes all its checks. One event
  counts for one expected event only, so two expected events with the same checks
  need two events. Events are assigned oldest first, in the order the expected
  events were added: add the specific ones before the broad ones.
- `--once`, `--never`, `--min` and `--max` bound the count; the default is at least
  once. `--settle` keeps listening after every expected event has arrived, so a
  late extra still fails `--once` or `--never`.
- The node's own assertions run on every event an expected event claimed.
- A template with no value (its step failed) fails only its expected event, with
  `not evaluated`. The node fails with `WEBHOOK_WAIT_EXPECTATIONS_FAILED`, and for
  an expected event that found nothing, the result names the closest request and
  each check's expected and actual value.

Remove one with `echopoint flow node expect remove <flow-id> <node-id> "<name>"`.

A wait without expected events keeps its older behaviour: it waits for the first
request that passes its assertions.

The same commands manage an email wait (`--type email_wait`). Its checks read the
message: `$.subject`, `$.envelope_to`, `$.code` and the other outputs, `body` (the
text), `header:From`, `html:<selector>[@attribute]` and `regex:<pattern>`:

```bash
echopoint flow node add <flow-id> --id verify --type email_wait --name "Verification email" \
  --timeout 60000 --link-pattern '/verify' --after signup
echopoint flow node assertion add <flow-id> verify --extractor json_path --path '$.subject' \
  --operator contains --value Verify
echopoint flow node output add <flow-id> verify --name code --extractor json_path --path '$.code' --secret
```

## Edge Management

Connect nodes to define execution flow.

### Add Edge

**Success Edge:**
```bash
echopoint flow edge add <flow-id> \
  --from <source-node-id> \
  --to <target-node-id> \
  --type success
```

**Failure Edge:**
```bash
echopoint flow edge add <flow-id> \
  --from <source-node-id> \
  --to <error-handler-node-id> \
  --type failure
```

The target must run after a failure: create it with `flow node add --run-when always`, or set
`run_when: always` in a flow file. Otherwise the API answers 400 `FAILURE_EDGE_TARGET_NEVER_RUNS`,
because an `on_success` step is skipped when its source fails. `flow node update` cannot change
`run_when`: for an existing target, set it in a flow file and run `flow update -f`.

**Flags:**
- `--from` (required): Source node ID
- `--to` (required): Target node ID
- `--type`: Edge type - `success` (default) or `failure`

### Remove Edge
```bash
echopoint flow edge remove <flow-id> <edge-id>
```

View edge IDs with `echopoint flow view <flow-id> -o json`.

---

## Complete Example

Create a complete CRUD flow step by step:

```bash
#!/bin/bash
set -e

# Authenticate
ECHOPOINT_API_URL=http://localhost:8080 echopoint auth login

# Create empty flow
FLOW_ID=$(echopoint flow create --name "Product API Test" | grep "ID:" | awk '{print $2}')

# Step 1: Login and extract token
LOGIN_NODE=$(echopoint flow node add "$FLOW_ID" \
  --type request \
  --name "Login" \
  --method POST \
  --url "https://api.example.com/auth/login" \
  --headers '{"Content-Type": "application/json"}' \
  --body '{"email": "{{input.email}}", "password": "{{input.password}}"}' \
  | grep -o 'Node added: [^[:space:]]*' | awk '{print $3}')

echopoint flow node output add "$FLOW_ID" "$LOGIN_NODE" \
  --name "token" \
  --extractor json_path \
  --path "$.accessToken"

# Step 2: Create resource
CREATE_NODE=$(echopoint flow node add "$FLOW_ID" \
  --type request \
  --name "Create Product" \
  --method POST \
  --url "https://api.example.com/products" \
  --headers "{\"Authorization\": \"Bearer {{$LOGIN_NODE.outputs.token}}\"}" \
  --body '{"name": "{{input.product_name}}"}' \
  | grep -o 'Node added: [^[:space:]]*' | awk '{print $3}')

echopoint flow node output add "$FLOW_ID" "$CREATE_NODE" \
  --name "product_id" \
  --extractor json_path \
  --path "$.id"

echopoint flow node assertion add "$FLOW_ID" "$CREATE_NODE" \
  --extractor status_code \
  --operator equals \
  --value "201"

# Step 3: Get resource
GET_NODE=$(echopoint flow node add "$FLOW_ID" \
  --type request \
  --name "Get Product" \
  --method GET \
  --url "https://api.example.com/products/{{$CREATE_NODE.outputs.product_id}}" \
  --headers "{\"Authorization\": \"Bearer {{$LOGIN_NODE.outputs.token}}\"}" \
  | grep -o 'Node added: [^[:space:]]*' | awk '{print $3}')

echopoint flow node assertion add "$FLOW_ID" "$GET_NODE" \
  --extractor status_code \
  --operator equals \
  --value "200"

# Connect nodes
echopoint flow edge add "$FLOW_ID" --from "$LOGIN_NODE" --to "$CREATE_NODE" --type success
echopoint flow edge add "$FLOW_ID" --from "$CREATE_NODE" --to "$GET_NODE" --type success

echo "Flow created: $FLOW_ID"
```

---

## Generated Values

A `{{$name}}` template is generated by the runner, fresh for each run: `{{$email}}`,
`{{$uuid}}`, `{{$runId}}` (the same everywhere in one run), `{{$int:1:100}}`. Use them for
anything a flow creates, so a second run does not collide with the first.

Time generators take an offset, a duration with a sign, applied to the start of the run:

```bash
# An invitation that expires 20 seconds into the run, then a delay past it
echopoint flow node add <flow-id> --id invite-x --type request --name "Invite X" --method POST \
  --url "{{apiUrl}}/invitations" \
  --body '{"email":"{{$email}}","expires_at":"{{$isoTimestamp:+20s}}"}'
echopoint flow node add <flow-id> --id wait-x --type delay --name "Wait For X To Expire" \
  --duration 21000 --after invite-x
```

`{{$isoTimestamp:+20s}}`, `{{$timestamp:-1h}}` and `{{$isoTimestamp:90m}}` all work. A malformed
offset is left in the request as written, so the call fails loudly instead of sending a wrong
time.

## Tips

1. **Node IDs**: Use `echopoint flow view <flow-id> -o json` to see all node IDs
2. **Overview**: Use `echopoint flow view <flow-id>` for a quick summary
3. **Variables**: Use `{{input.<name>}}` for flow inputs and `{{<node-id>.outputs.<name>}}` for node outputs
4. **Validation**: Add assertions to validate responses before proceeding to next nodes
5. **Ordering**: Nodes execute in the order defined by edges, not creation order
