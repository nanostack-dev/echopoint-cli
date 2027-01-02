# Echopoint CLI

Contributor and agent guidance: [documentation index](docs/README.md) and [AGENTS.md](AGENTS.md). This repository works as a standalone checkout.

Terminal-first tooling for EchoPoint. Manage flows and their executions, monitors, OpenAPI specs, collections, status pages, and the variables of an organization from a fast CLI, and run flows from your terminal or CI.

## Installation

### Quick Install (macOS/Linux)

```bash
curl -fsSL https://raw.githubusercontent.com/nanostack-dev/echopoint-cli/main/install.sh | sh
```

Installs to `~/.local/bin` (honoring `$XDG_BIN_HOME`) — **no sudo required** —
verifies the release checksum, and adds the directory to your shell `PATH`.
Open a new terminal afterwards, or run `. ~/.echopoint/env`.

Options (pass after `-s --`):

```bash
# Custom install directory
curl -fsSL .../install.sh | sh -s -- --dir /usr/local/bin

# Pin a version, or don't touch shell PATH
curl -fsSL .../install.sh | sh -s -- --version v0.3.0 --no-modify-path
```

### Quick Install (Windows / PowerShell)

```powershell
irm https://raw.githubusercontent.com/nanostack-dev/echopoint-cli/main/install.ps1 | iex
```

Installs to `%LOCALAPPDATA%\Programs\echopoint`, verifies the checksum, and adds
it to your user `PATH`. No administrator rights required.

### Manual Download

Download the latest release for your platform from
[GitHub Releases](https://github.com/nanostack-dev/echopoint-cli/releases),
extract it, and move the `echopoint` binary onto your `PATH`.

### From Source

```bash
git clone https://github.com/nanostack-dev/echopoint-cli.git
cd echopoint-cli
go build -o echopoint ./cmd/echopoint
```

## Updating

The CLI can update itself in place from the latest GitHub release:

```bash
# Check whether a newer version is available
echopoint update --check

# Download and install the latest release (verifies the checksum)
echopoint update

# Show the installed version
echopoint version
```

Alternatively, re-run the quick-install script above — it always fetches the
latest release.

## Features

- Browser-based OAuth authentication via Clerk
- Manage flows with granular node, edge, and assertion control
- Run a flow file from disk without an account, browser steps included (`flow run -f`)
- Test the app on your computer with a stored flow and the values of an environment, without storing the run (`flow run --value`, `--no-record`)
- Run a flow from the CLI as an Ephemeral runner (`flow run`), or ask EchoPoint to run it on Cloud or a Self-hosted runner (`flow launch`)
- Organize flows into folders, and bulk-move them by id, search, or tag
- Keep [OpenAPI specs](docs/specs.md) in EchoPoint: create, push, pull, check, lint, diff, and edit them by slug
- Configure and publish [public status pages](docs/status-pages.md), including anonymous verification
- Run flows on a schedule with [monitors](docs/monitors.md), measure their health with a health policy, and run diagnostics
- Read [execution analytics](docs/technical/analytics.md): runs, failures, run time and HTTP calls per organization, flow and endpoint
- Manage collections with OpenAPI import support
- Variables for an organization, its environments, and each flow
- Flow reuse via module nodes (run a flow inside another flow)
- JSON/YAML/Table output formats
- Tab completion of flows, folders, executions, collections, environments and profiles
- Configuration profiles for switching between API targets
- Built-in self-update from GitHub releases
- `echopoint api <path>`: call any API endpoint with the CLI's credentials, like `gh api` ([raw API calls](docs/api.md))

## Quick Start

```bash
# Authenticate (opens browser)
echopoint auth login

# List your flows
echopoint flow list

# Create an empty flow
echopoint flow create --name "My API Test"

# Add nodes to a flow
echopoint flow node add <flow-id> --type request --name "Login" --method POST --url "https://api.example.com/login"

# Set variables
echopoint flow env set <flow-id> --var API_KEY=secret --var BASE_URL=https://api.example.com

# Run it from here and wait for the result
echopoint flow run <flow-id>
```

## MCP

The CLI no longer runs an MCP server. The Echopoint API serves MCP remotely
(Streamable HTTP, OAuth sign-in):

```bash
claude mcp add --transport http echopoint https://mcp.echopoint.dev/mcp
```

See [docs/mcp.md](docs/mcp.md) for the removal and its history.

A coding agent that drives the CLI itself reads the [Echopoint skill](skills/echopoint/SKILL.md):
setup, a first flow with assertions, running it, CI and monitors, in copy-paste steps.

## Authentication

Echopoint uses Clerk session JWTs. Credentials are stored per profile in
`~/.echopoint/credentials/<profile>.json`.

### Browser Login (Recommended)

```bash
echopoint auth login
```

This opens a browser window to authenticate via Google, GitHub, or email/password.
The production and dev APIs sign in with OAuth 2.0 and PKCE, and that session
renews itself (the local API at `localhost:8080` uses the dev settings). See
[docs/auth.md](docs/auth.md).
Login saves your first organization as the profile's default. A stored session
saved without one (because `/me` failed or listed no organization at login) picks
it up later: the first command needing it asks `/me`, uses your only organization
and saves it. If you belong to several, the command names them and asks for
`--org`.

### Token for one command

```bash
echopoint flow list --token "<SESSION_JWT>"
```

`--token` supplies a session for that command only; `auth login` does not read
or store it.

### Environment Variable

```bash
ECHOPOINT_TOKEN="<SESSION_JWT>" echopoint flow list
```

### Organization API Key

Store an organization API key (no browser) and use it for subsequent commands:

```bash
echopoint auth login --api-key "<ORG_API_KEY>"
```

The organization is resolved from the key, so no organization id is required.
A session and an API key can both be stored on the same profile — the **session
(Bearer) is preferred** when both are present. Pass `--default` to prefer the
API key instead:

```bash
echopoint auth login --api-key "<ORG_API_KEY>" --default
```

Resolution order for each command: an explicit `--api-key` / `ECHOPOINT_API_KEY`
wins, then the stored credential per the profile's preference (session by
default, API key when preferred or when no session is stored). `echopoint auth
status` shows what's stored and which is preferred.

## Profiles

By default the CLI talks to `https://api.echopoint.dev`. Profiles let you point
the CLI at a different API base URL (for example a self-hosted or alternate
environment) and switch between them. Each profile keeps its own stored
credentials, so you stay logged in to every environment independently.

```bash
# Create a profile that overrides the API base URL
echopoint profile add staging \
  --api-url https://staging.example.com \
  --frontend-url https://app.staging.example.com

# Optional: sign in with OAuth 2.0 PKCE (set both; the dev API has them built in)
echopoint profile add staging --api-url https://staging.example.com \
  --oauth-issuer https://issuer.example.com --oauth-client-id <client-id>

# List profiles (the active one is marked with *)
echopoint profile list

# Switch the active profile
echopoint profile use staging

# Show the active profile
echopoint profile current

# Reset back to the default (api.echopoint.dev)
echopoint profile use default

# Delete a profile (also removes its stored credentials)
echopoint profile delete staging
```

A **profile** is the CLI's API target; it is not an environment (`dev`, `prd`), which is a
named overlay of variables, shared by the organization or owned by one workspace. Select a profile for a single command
without switching the active one:

```bash
echopoint --profile staging flow list
# or
ECHOPOINT_PROFILE=staging echopoint flow list
```

The `default` profile always targets `https://api.echopoint.dev` and cannot be
modified or removed.

## Commands

Nouns are singular and the plural stays as an alias: `flow` (`flows`), `collection`
(`collections`), `monitor` (`monitors`), `status-page` (`status-pages`). `echopoint --help` groups the commands:

| Group | Commands |
|-------|----------|
| Resources | `analytics`, `flow`, `monitor`, `spec`, `collection`, `status-page`, `org` |
| Account and setup | `auth`, `profile`, `config` |
| Tools | `api`, `completion`, `update`, `version` |

Every command has an `Example:` in its `--help`. An unknown subcommand fails with suggestions.

### Conventions

- **One read verb: `view`.** `flow view`, `collection view`, `status-page view`,
  `flow execution view`, `flow env view`, `org view`, `org env view`, `workspace env view`, `spec view` and `config view` show one thing; `get` and
  `show` still work as aliases of `view`. `list` shows many.
- **A file is always `-f/--file`.** `flow create`, `flow update`, `collection import`,
  `org env import`, `workspace env import`, `flow env set`, `monitor create|update|estimate`, `status-page save`, `status-page validate` and the
  `spec` commands take it that way; a file typed as an argument fails with
  `pass the file with -f`. `-f -` reads stdin where the command says so
  (`status-page save|validate`, `monitor create|update|estimate`).
- **Specs are named by their slug; flows by their id.** A spec's `<slug>` is unique and
  its title is free text. A flow is `<flow-id>`, the id `flow list` shows; anything else
  fails before any request.
- **Deleting a whole resource asks; editing part of one does not.** `flow delete`,
  `collection delete`, `flow folder delete`, `flow env delete`, `org env delete`,
  `org env environments delete`, `workspace env environments delete`, `profile delete`, `config reset` and
  `monitor delete` and `status-page unpublish` ask `Delete flow <id>? [y/N]` on stderr when stdin and
  stdout are terminals; anything but `y` or `yes` cancels with exit code 2. Without a
  terminal they refuse (`pass --yes to delete flow <id> without a prompt`) unless
  `-y/--yes` is given. `env unset`, removing a node, edge, assertion or output, and the
  `spec` edit `remove` commands never ask.
- **Output.** `-o table|json|yaml` is global. YAML uses the key names of the JSON.
- **Precedence.** A flag beats an environment variable, which beats the config:
  `--api-url` over `ECHOPOINT_API_URL`, `-o` over `ECHOPOINT_OUTPUT_FORMAT`, `--profile`
  over `ECHOPOINT_PROFILE`, `--org` over `ECHOPOINT_ORGANIZATION_ID` over the stored
  session's organization.

### Global flags

| Flag | |
|------|-|
| `-o, --output` | `table` (default), `json`, `yaml` |
| `--workspace` | Workspace ID (`ECHOPOINT_WORKSPACE_ID`); required by workspace-scoped API operations |
| `--org` | Organization ID (`ECHOPOINT_ORGANIZATION_ID`); `--organization-id` is a hidden alias |
| `--profile` | API target, for one command |
| `--api-url`, `--api-key`, `--token`, `--config`, `--debug` | |
| `-y, --yes` | Skip the confirmation of a command that deletes a whole resource |

### Flows

```bash
# List flows: NAME, ID, ROLE, UPDATED. Listings page by cursor: -o json carries next_cursor,
# the table says how to pass it with --cursor, and --all follows it to the end.
echopoint flow list
echopoint flow list -o json
echopoint flow list --limit 50 --cursor <next_cursor> -o json
echopoint flow list --all -o json
echopoint flow view <flow-id>
echopoint flow view <flow-id> -o json

# Create: an empty flow, or one from a flow file (exactly one of --name and -f).
# -f compiles *.flow.yaml and sends the JSON the API stores. --json sends a JSON file unchanged.
echopoint flow create --name "Checkout smoke"
echopoint flow create -f flows/checkout.flow.yaml
echopoint flow create -f flow.json --json

# Update, from a flow file or by flags (exactly one of the two)
echopoint flow update <flow-id> -f flows/checkout.flow.yaml
echopoint flow update <flow-id> -f flow.json --json
echopoint flow update <flow-id> --name "Checkout smoke test" --description "Runs after deploy"

# Delete
echopoint flow delete <flow-id>
echopoint flow delete <flow-id> --yes
```

A flow file names its nodes. `next` says what runs after a node. `expect` is the check. `flow compile --check` lints the file and does not call the API.

```yaml
# flows/checkout.flow.yaml
name: Checkout
tags: [checkout]
nodes:
  create:
    request:
      method: POST
      url: "{{base}}/orders"
      headers:
        Authorization: "Bearer {{token}}"
      body:
        sku: "{{sku}}"
    expect: "status: 201"
    outputs:
      orderId: $.id
    next: fetch
  fetch:
    request:
      method: GET
      url: "{{base}}/orders/{{create.orderId}}"
    expect:
      - "status: 200"
      - "$.sku equals {{sku}}"
```

```bash
echopoint flow compile -f flows/checkout.flow.yaml --check
echopoint flow create -f flows/checkout.flow.yaml
```

### Running Flows

`flow run` and `flow launch` are different commands. A flow runs on **Cloud**
(EchoPoint runs it), on a **Self-hosted** runner (a long-lived runner you operate), or on
an **Ephemeral** runner (a short-lived runner the caller operates).

```bash
# Run it here: this CLI is the Ephemeral runner. It waits, shows live progress, and exits
# 0 (passed), 1 (failed), 2 (cancelled), 3 (error) or 4 (timeout).
echopoint flow run <flow-id>
echopoint flow run <flow-id> <flow-id> --parallel 2 -e dev -o json
echopoint flow run --tag smoke                    # the tests with the tag, no function or automation
echopoint flow run --tag smoke --max-flows 200    # a suite past the default cap of 50

# The same, with your own app in place of the one of dev, and nothing stored in EchoPoint.
echopoint flow run <flow-id> -e dev --value appUrl=http://localhost:3000
echopoint flow run <flow-id> -e dev --no-record

# Run a flow file from disk on this machine: no account, nothing stored in EchoPoint.
echopoint flow run -f e2e/open-shop.flow.yaml --value appUrl=http://localhost:3000
echopoint flow run -f e2e/a.flow.yaml -f e2e/b.flow.yaml --root e2e --parallel 2 \
  --values-file values.yaml --secret-env password=SHOP_PASSWORD --artifacts out --video

# Ask EchoPoint to run it on Cloud or a Self-hosted runner: prints the execution id and returns.
echopoint flow launch <flow-id>
echopoint flow launch <flow-id> --runner self_hosted -e prd

# Look at the executions
echopoint flow execution list <flow-id>
echopoint flow execution view <flow-id> <execution-id>
echopoint flow execution tests <flow-id> <execution-id>   # the tests its Run tests steps started

# List the tests a Run tests step would run now; nothing starts
echopoint flow preview-tests <flow-id> -f step.yaml
```

`-e/--environment` overlays a named environment on both. `echopoint flows run ... -o json` is
what the [GitHub Action](docs/github-action.md) runs; it is the same command as `flow run`.
A step follows a redirect only with `follow_redirects: true`; CLI v7.13.0 and older always
followed ([Redirects](docs/flows.md#redirects)).
A browser step runs in Chromium of this machine. See [Run a flow file](docs/flows.md#run-a-flow-file)
for the values, the steps that need EchoPoint, the artifacts and the browser.

### Running One Step

```bash
# Run one postgres or redis step of a saved flow from this machine and print its rows or reply.
echopoint step run <flow-id> <node-id> --env dev --value signup.email=ada@example.com
echopoint step run <flow-id> <node-id> --writes rollback   # run the write, show the rows, keep nothing
echopoint step run <flow-id> <node-id> --writes commit --yes
```

See [Run One Step](docs/flows.md#run-one-step).

### Flow Folders and Tags

```bash
echopoint flow folder list
echopoint flow folder create "Anchor/Identity"
echopoint flow folder rename "Anchor/Identity" "Identity and access"
echopoint flow folder move "Identity" --to "Anchor"
echopoint flow folder delete "Anchor/Identity"
echopoint flow move <flow-id> <flow-id> --to "Anchor/Identity"
echopoint flow tag <flow-id> --add smoke
```

### Flow Nodes

```bash
# Add request node
echopoint flow node add <flow-id> \
  --type request \
  --name "API Call" \
  --method POST \
  --url "https://api.example.com/endpoint" \
  --headers '{"Content-Type": "application/json"}' \
  --body '{"key": "value"}'

# Add delay node
echopoint flow node add <flow-id> \
  --type delay \
  --name "Wait" \
  --duration 5000

# Add module node (run another flow inside this one — flow reuse)
echopoint flow node add <flow-id> \
  --type module \
  --name "Login" \
  --flow-id <child-flow-id> \
  --input email={{userEmail}} \
  --input password={{userPassword}} \
  --output token=authToken

# Remove node
echopoint flow node remove <flow-id> <node-id>

# Update node
echopoint flow node update <flow-id> <node-id> --name "New Name"
```

### Database Steps

A `postgres` or `redis` step writes to a database the workspace connected for
the environment (Postgres, Redis or Valkey) and shows the write worked: the
rows a statement returned or the reply of a command. Such a flow runs only on a
self-hosted runner or with `echopoint flow run`, which must reach the database.
See [docs/flows.md](docs/flows.md) for the flow-file syntax.

### Module Nodes (Flow Reuse)

A **module node** runs another flow as a step inside the current flow, so a flow
can be composed from smaller reusable flows.

- `--flow-id` — ID of the child flow to run (required).
- `--input key=value` — bind a child input from a parent variable or upstream
  output. Repeatable. Values support `{{template}}` substitution.
- `--output parentName=childKey` — expose a child final-output key under
  `parentName` for downstream nodes in the parent flow. Repeatable.

```bash
echopoint flow node add <parent-flow> \
  --type module \
  --name "Authenticate" \
  --flow-id <auth-flow-id> \
  --input baseUrl={{apiUrl}} \
  --output token=sessionToken

# Downstream nodes then reference {{<module-node-id>.sessionToken}}
```

### Node Outputs

```bash
# Add JSONPath output
echopoint flow node output add <flow-id> <node-id> \
  --name "token" \
  --extractor json_path \
  --path "$.accessToken"

# Add body output
echopoint flow node output add <flow-id> <node-id> \
  --name "response" \
  --extractor body

# Remove output
echopoint flow node output remove <flow-id> <node-id> <output-name>
```

### Node Assertions

```bash
# Add status code assertion
echopoint flow node assertion add <flow-id> <node-id> \
  --extractor status_code \
  --operator equals \
  --value "200"

# Add JSONPath assertion
echopoint flow node assertion add <flow-id> <node-id> \
  --extractor json_path \
  --path "$.status" \
  --operator equals \
  --value "success"

# Remove assertion
echopoint flow node assertion remove <flow-id> <node-id> <index>
```

### Flow Edges

```bash
# Connect nodes
echopoint flow edge add <flow-id> \
  --from <source-node-id> \
  --to <target-node-id> \
  --type success

# Remove edge
echopoint flow edge remove <flow-id> <edge-id>
```

### Flow Variables

```bash
# Get variables
echopoint flow env view <flow-id>

# Set variables, inline or from a JSON or dotenv file
echopoint flow env set <flow-id> --var KEY=value --var KEY2=value2
echopoint flow env set <flow-id> -f vars.env

# Delete all variables of a flow (asks first)
echopoint flow env delete <flow-id>
```

### Organization

```bash
# Show the organization's name and id
echopoint org view -o json

# Rename it (needs organization:update, which admins hold)
echopoint org rename "Acme Payments"
```

### Variables and Environments

An **environment** is a named overlay of variables (`dev`, `prd`). The organization's
environments are shared: every workspace sees them. A workspace can also have its own.
A name is unique in the organization. A run resolves organization base < organization
environment < workspace base < workspace environment < flow variables
([environment management](docs/environment-management.md)).

```bash
echopoint org env view -e prd
echopoint org env set -e prd --var BASE_URL=https://api.example.com
echopoint org env import -f vars.env -e prd --secret
echopoint org env environments list
echopoint org env environments create prd
echopoint org env environments delete prd    # refused while a workspace holds values in it
echopoint org env delete                     # every organization value; the environments stay

# the workspace --workspace selects (without it, the organization's oldest workspace)
echopoint workspace env view
echopoint workspace env set -e prd --var BASE_URL=https://payments.example.com
echopoint workspace env environments list    # shared and own, with their scope
echopoint workspace env environments create sandbox
echopoint workspace env environments delete sandbox
```

### OpenAPI Specs

```bash
echopoint spec list
echopoint spec view pets-api
echopoint spec push pets-api -f openapi.yaml
echopoint spec pull pets-api -f openapi.yaml
```

See [docs/specs.md](docs/specs.md) for the rest.

### Collections

```bash
echopoint collection list
echopoint collection view <id>
echopoint collection create --name "My collection"
echopoint collection update <id> --name "New name"
echopoint collection delete <id>
echopoint collection import -f ./openapi.json --name "My API"
```

### Workspaces

A workspace holds flows, collections, webhooks, monitors and specs. A member
reaches it only through a role held on it; an organization admin joins the
others. The workspace commands read your session, so they need `auth login`.

```bash
echopoint workspace list                                   # the workspaces you can open, with your role
echopoint workspace search                                 # every workspace of the organization (admins)
echopoint workspace join <workspace-id>                    # become its workspace_admin (admins)
echopoint workspace create --name Payments                 # you become its workspace_admin
echopoint workspace rename <workspace-id> --name "Payments EU"
echopoint workspace role list <workspace-id>               # workspace_admin, workspace_editor, workspace_viewer
echopoint workspace member list <workspace-id>
echopoint workspace member set <workspace-id> <user-id> --role workspace_editor
echopoint workspace member remove <workspace-id> <user-id>
echopoint workspace test-grant list <workspace-id>         # who else may run the tests of this workspace
echopoint workspace test-grant add <workspace-id> <granted-workspace-id>
echopoint workspace test-grant remove <workspace-id> <granted-workspace-id>
```

Adding an organization member to a workspace takes effect at once, with no
invitation. Nobody changes or removes their own role.

An automation with a Run tests step can run the tests of another workspace only
when that workspace grants it with `workspace test-grant add`. The tests run in
their own workspace, with its variables and secrets.

### Monitors

```bash
echopoint monitor list --enabled --has-health-policy -o json
echopoint monitor estimate -f estimate.yaml
echopoint monitor create -f monitor.yaml
echopoint monitor view <monitor-id>
echopoint monitor update <monitor-id> -f monitor.yaml
echopoint monitor run <monitor-id>
echopoint monitor runs <monitor-id>
echopoint monitor run-view <monitor-id> <run-id>
echopoint monitor pause <monitor-id>
echopoint monitor resume <monitor-id>
echopoint monitor delete <monitor-id> --yes
```

A monitor runs the flows it selects on a cron or interval cadence. With a health policy
it also measures health, and a status page binds it with `monitor_bindings`. See
[docs/monitors.md](docs/monitors.md).

**Breaking change.** The `probe` commands are removed: a probe is now a monitor with a
`health_policy` (API 11.0.0), and status pages bind monitors with
`monitor_bindings` instead of `probe_bindings` and `binding`.
`status-page binding-options` is removed. Use this CLI only with an API that serves
11.0.0.

### Integrations

```bash
echopoint integration list
echopoint integration view stripe
echopoint integration items stripe --kind operation --area billing --search invoice
echopoint integration refuse stripe operation:customer.delete event:charge.dispute.created
echopoint integration accept stripe operation:customer.delete
echopoint integration connections stripe
echopoint integration connect stripe --env dev < stripe-test-key.txt
printf '%s' "$DATABASE_URL" | echopoint integration connect postgres --env dev --allow-writes
printf '%s' "$REDIS_URL" | echopoint integration connect redis --env dev
echopoint integration disconnect stripe --env dev --yes
```

An integration ships reviewed operations, which become request nodes, and events,
which become expected webhook events. A workspace accepts every item until it
refuses one. `connect` reads a restricted test key from standard input, refuses a
live key, checks it with the vendor and registers a signed capture webhook. Using
an integration's nodes needs it in the organization's plan.

A database (`postgres`, `redis`, `valkey`) connects the same way with its
connection URL on standard input. Echopoint stores the URL encrypted and never
connects to it: a self-hosted runner or `echopoint flow run` runs the database
steps, so the database only has to be reachable from there. Its steps may only
read until you connect it with `--allow-writes`; connecting again without the
flag takes writes away. `integration connections` shows the choice in its
`Writes` column.

### Status Pages

```bash
echopoint status-page view
echopoint status-page validate -f page.json
echopoint status-page save -f page.json
echopoint status-page publish --expected-draft-version 1 --expected-intent-version 0
echopoint status-page unpublish --expected-intent-version 1
```

See [docs/status-pages.md](docs/status-pages.md).

### Execution Analytics

```bash
echopoint analytics summary                    # --window 24h, 7d (default) or 30d
echopoint analytics flows --window 30d
echopoint analytics endpoints --flow-id <flow-id> -o json
```

See [docs/technical/analytics.md](docs/technical/analytics.md).

### Configuration

```bash
echopoint config view
echopoint config set defaults.output_format json
echopoint config reset            # asks first; removes every profile
```

### Completion

Flows (as `<id>`, with their name and folder), folders, executions of the flow already typed, collections, environments (`-e`,
`org env environments delete` and `workspace env environments delete`) and profiles (`profile use|delete`, `--profile`)
complete with Tab, next to spec slugs and versions:

```bash
echopoint completion zsh > "${fpath[1]}/_echopoint"   # or bash, fish, powershell
```

## Configuration

```bash
echopoint config show
echopoint config set api.base_url https://api.echopoint.dev
```

## Configuration

Default config file: `~/.echopoint/config.yaml`

```yaml
current_profile: staging

profiles:
  staging:
    api_base_url: "https://staging.example.com"
    timeout: 30s

defaults:
  output_format: "table"
```

### Environment Variables

| Variable | Description |
|----------|-------------|
| `ECHOPOINT_API_URL` | API base URL (`--api-url` wins) |
| `ECHOPOINT_OUTPUT_FORMAT` | Default output format (table/json/yaml) (`-o` wins) |
| `ECHOPOINT_TOKEN` | Session token |
| `ECHOPOINT_API_KEY` | Organization API key |
| `ECHOPOINT_WORKSPACE_ID` | Explicit workspace selection (same as `--workspace`); the CLI never chooses one |
| `ECHOPOINT_ORGANIZATION_ID` | Organization ID (same as `--org`) |
| `ECHOPOINT_PROFILE` | Profile to use |
| `ECHOPOINT_CONFIG` | Config file path |
| `ECHOPOINT_VALUE_<name>` | A value that `flow run` uses in place of the one of the environment. A flow that reads it runs [without a record](docs/flows.md#run-a-stored-flow-without-storing-the-run) |
| `ECHOPOINT_SECRET_<name>` | The same for a secret; every output shows `***` |

### Using with Local Development

```bash
# Point to local backend
echopoint --api-url http://localhost:8080 flow list
```

## Development

### Generate API Client

```bash
go generate ./internal/api
```

### Run Tests

```bash
go test ./...
```

### Build

```bash
go build -o echopoint ./cmd/echopoint
```

### Lint

```bash
golangci-lint run
```

## Documentation

See the [docs/](./docs/) directory for detailed documentation:

- [Flow Management](./docs/flows.md) - Comprehensive guide to managing and running flows
- [Running flows in CI](./docs/github-action.md) - `flow run` and the GitHub Action
- [OpenAPI specs](./docs/specs.md) - Keep OpenAPI specs in EchoPoint: create, push, pull, check, lint, diff, and edit them by slug
- [Execution analytics](./docs/technical/analytics.md) - Runs, failures, run time and HTTP calls of the organization's finished runs

## License

MIT


Workspace operations require an explicit workspace ID with `--workspace` or
`ECHOPOINT_WORKSPACE_ID`. The flag takes precedence. Selection applies to generated
requests and ephemeral launch/claim calls. Job-token completion retains
its existing runner protocol. Organization settings and status pages need no workspace.
