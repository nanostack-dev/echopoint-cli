# Webhook chaos: `echopoint chaos stripe`

`echopoint chaos stripe` captures Stripe test-mode events through the Stripe CLI, then delivers them to your local webhook endpoint with faults, so a handler's behaviour under duplicates, reordering, concurrency and stale signatures shows up before production. It needs no Echopoint sign-in, and nothing is sent to Echopoint unless you pass `--upload`.

```sh
echopoint chaos stripe --forward-to http://localhost:3000/webhooks/stripe
echopoint chaos stripe --forward-to http://localhost:3000/webhooks/stripe \
  --events checkout.session.completed,invoice.paid --repeat 20 -o json
echopoint chaos stripe --forward-to http://localhost:3000/webhooks/stripe --check orders.flow.yaml
echopoint chaos stripe --forward-to http://localhost:3000/webhooks/stripe --schedule reorder --seed 7341
echopoint chaos stripe --forward-to http://localhost:3000/webhooks/stripe --schedule baseline --check orders.flow.yaml
```

## How a run goes

1. `--forward-to` must be an http(s) URL whose host resolves only to loopback addresses (`127.0.0.0/8`, `::1`). Anything else exits 2 before any connection. Deliveries use a client pinned to the resolved loopback addresses, tried in turn (`localhost` is often `[::1, 127.0.0.1]` while the app listens on one of them), with no proxy, no redirects (a redirect fails the delivery) and a 10 s timeout.
2. `stripe` must be on PATH ([install](https://docs.stripe.com/stripe-cli)), or the command exits 2 with that hint.
3. The command reads the signing secret with `stripe listen --print-secret`, starts `stripe listen --forward-to` its own loopback receiver (`--events` is passed through) and tells you to trigger events, for example `stripe trigger checkout.session.completed`. The output of the Stripe CLI is kept in a 4 KB buffer for a failure message and is never printed otherwise; any `whsec_...` in it is redacted. If `stripe listen` exits before the window closes, the command exits 2 with that redacted tail. `--wait` (default 2 minutes) is how long to wait for the first event; on timeout the command exits 2. The first event signed with a secret other than the one `--print-secret` reported is ignored and prints one line saying so.
4. The receiver verifies each Stripe signature (5-minute tolerance, unknown entries such as `v0` ignored) and answers 400 to an invalid one. A verified event whose `livemode` is `true`, absent or unreadable stops everything: nothing is delivered and the exit code is 2.
5. The window closes after 1 s without an event, 10 s after the first event, or at 50 events. These are constants, not flags.
6. Each delivery is signed fresh with `Stripe-Signature: t=<unix>,v1=<hmac-sha256>` (only `t` and `v1`) over the stored raw bytes, never a re-encoded body.

## Schedules

`--schedule` picks what runs: `default`, `baseline` or `reorder`. There is no per-fault selector.

| Schedule | Run by | What it sends | Expected |
| --- | --- | --- | --- |
| `burst` | `default` | Each event as 5 concurrent copies released together (starts within 50 ms), repeated `--repeat` times (default 10). It is the first delivery of every event. | 2xx. If the first wave gets no 2xx the run stops, exit 2, with the HTTP status; a 400, 401 or 403 adds that the app may verify with a different secret than `stripe listen`. |
| `duplicate` | `default` | Each event twice in sequence, same id and body, fresh timestamps. | 2xx |
| `stale_signature` | `default` | Each event signed 10 minutes in the past. | 4xx. A 2xx is the finding `accepts_stale_signature`. |
| `baseline` | `--schedule baseline` | Each event once, in arrival order, and nothing else. Use it to check that a `--check` passes on a plain delivery. | 2xx. A non-2xx stops the run, exit 2. |
| `reorder` | `--schedule reorder` | The window sorted by event type (stable), then shuffled with `--seed`, as the first delivery. | 2xx. Fewer than two events in the window is exit 2: nothing is delivered and reorder is not reported as tested. |

A window gives each event exactly one first delivery, and a race or an ordering bug shows only on a first delivery: after any other schedule the app already knows the event id. So the default run puts burst first, and reorder is its own run on a fresh window; it never follows another schedule.

The seed only matters for `--schedule reorder`. It is `--seed` or a random value, is always uploaded (the API requires it) and is printed for reorder runs. Sorting by type first makes the same seed give the same type sequence whatever the arrival order. It does not make a race reproduce, so a rerun is "same sequence, not same outcome". The `rerun` line carries `--schedule reorder --seed N` for a reorder run, `--schedule baseline` for a baseline run and no seed for a default run.

## `--check file.flow.yaml`

After each schedule except `stale_signature` the flow file runs offline on the embedded engine, with the inputs `event_ids` (array), `event_types` (array) and `schedule` (string) and a cap of 50 HTTP calls. Write assertions on your app, for example `GET /orders` has `$.count equals 1`. A failed assertion is the finding `check_failed` on that schedule, and no later schedule is checked (a later row gets its finding from its own status only). The command prints the failing node and the assertion up to `expected=...` on stderr, never the `actual=` value or any other text of the app's response. An interrupt or a live-mode event during a check exits 2, not `check_failed`. The flow file is compiled and checked before `stripe` starts. A flow that needs Echopoint is refused with exit 2: integration nodes, `module` nodes, `webhook_wait` and `email_wait` nodes, environment or secret variables, and any variable beyond the three inputs; dynamic variables such as `{{$uuid}}` are allowed, they resolve offline. A check flow you write may call any host it names: the CLI itself sends no event body, id or secret anywhere, but `{{event_ids}}` in a request of your flow goes where you point it.

## Report and exit codes

The default output is a table (schedule, steps, failed steps, finding, p50 and max latency), the seed and the rerun command (the `Seed:` line is meaningful for reorder runs only). `-o json` prints one object on stdout and nothing else:

```json
{"provider":"stripe","seed":7341,"cli_version":"v8.0.0","event_count":2,"event_types":["invoice.paid"],
 "duration_ms":412,"status":"failed","rerun":"echopoint chaos stripe --forward-to http://localhost:3000/webhooks/stripe",
 "schedules":[{"name":"burst","steps":20,"failed_steps":0,"finding":"check_failed"}]}
```

`finding` is one of `none`, `status_failed`, `accepts_stale_signature` and `check_failed`. A step is one HTTP delivery; a burst of 5 copies is 5 steps.

| Exit | Meaning |
| --- | --- |
| 0 | Every schedule passed. |
| 1 | A schedule has a finding. |
| 2 | Usage or environment error: a missing `--forward-to`, `--repeat 0`, an unknown `--schedule`, a bad target, `stripe` missing, `stripe listen` stopping early, no event within `--wait`, `--upload` without a session, a live event, the first burst wave (or the baseline) rejected, reorder with fewer than two events, a refused check flow, an interrupt. Messages go to stderr and stdout stays empty. |

## What never leaves the machine

Event bodies, event ids, the target URL, check flow text, the signing secret and the app's response text are never printed, logged or written to disk. The CLI itself sends none of these anywhere; a `--check` flow you write may call any host it names. Nothing is sent to Echopoint unless you pass `--upload`: without it the command makes no request to Echopoint or to the OAuth issuer (it does not even resolve stored credentials). The secret lives in memory only.

## `--upload`

`--upload` stores the run's summary in your workspace (`POST /chaos-runs`, permission `workspace.flows:execute`) after the local report is printed. It sends exactly the fields of `CreateChaosRunRequest` (`provider`, `seed`, `cli_version`, `event_count`, `event_types`, `duration_ms`, `status`, `schedules`): counts, Stripe event types, schedule names and findings. `rerun` is not sent. The API refuses any other field and any body over 16 KB.

- Credentials are resolved only with `--upload`. Without a signed-in session (or API key) the command exits 2 before `stripe listen` starts.
- On success the stored run id is printed on stderr (stdout stays the report).
- An upload failure prints a warning on stderr and keeps the run's own exit code (0 or 1); an upload never changes it.
- Random seeds are below 2^53 so they survive a JSON number in JavaScript; `--seed` accepts any int64.

The `Summary` struct in `internal/chaos/report.go` is both the `-o json` output and the upload source; `uploader` in `internal/commands/chaos.go` maps it to the generated request.

## Limits

- Stripe only, test mode only, one window per run, no replay and no capture file.
- Another `stripe listen` forwarding to your app delivers every event twice; the command prints a warning and does not look for such a process.
- A shared Stripe test account can put a teammate's events into the window; use `--events` and one sandbox per developer.
- An `https` target needs a certificate the CLI trusts.
- Real Stripe end to end is not covered by automated tests: they use a fake Stripe CLI.
