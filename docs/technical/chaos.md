# Webhook chaos: `echopoint chaos stripe`

`echopoint chaos stripe` captures Stripe test-mode events through the Stripe CLI, then delivers them to your local webhook endpoint with faults, so a handler's behaviour under duplicates, reordering, concurrency and stale signatures shows up before production. It needs no Echopoint sign-in and sends nothing to Echopoint.

```sh
echopoint chaos stripe --forward-to http://localhost:3000/webhooks/stripe
echopoint chaos stripe --forward-to http://localhost:3000/webhooks/stripe \
  --events checkout.session.completed,invoice.paid --seed 7341 --repeat 20 -o json
echopoint chaos stripe --forward-to http://localhost:3000/webhooks/stripe --check orders.flow.yaml
```

## How a run goes

1. `--forward-to` must be an http(s) URL whose host resolves only to loopback addresses (`127.0.0.0/8`, `::1`). Anything else exits 2 before any connection. Deliveries use a client pinned to the resolved loopback address, with no proxy, no redirects (a redirect fails the delivery) and a 10 s timeout.
2. `stripe` must be on PATH ([install](https://docs.stripe.com/stripe-cli)), or the command exits 2 with that hint.
3. The command reads the signing secret with `stripe listen --print-secret`, starts `stripe listen --forward-to` its own loopback receiver (`--events` is passed through) and tells you to trigger events, for example `stripe trigger checkout.session.completed`. The output of the Stripe CLI is discarded.
4. The receiver verifies each Stripe signature (5-minute tolerance, unknown entries such as `v0` ignored) and answers 400 to an invalid one. A verified event whose `livemode` is `true`, absent or unreadable stops everything: nothing is delivered and the exit code is 2.
5. The window closes after 1 s without an event, 10 s after the first event, or at 50 events. These are constants, not flags.
6. Each delivery is signed fresh with `Stripe-Signature: t=<unix>,v1=<hmac-sha256>` (only `t` and `v1`) over the stored raw bytes, never a re-encoded body.

## Schedules

| Schedule | What it sends | Expected |
| --- | --- | --- |
| `baseline` | Each event once, in arrival order. | 2xx. A non-2xx stops the run before any fault, exit 2: the app may verify with a different secret than `stripe listen`. |
| `duplicate` | Each event twice in sequence, same id and body, fresh timestamps. | 2xx |
| `reorder` | The window shuffled once, with `--seed`. | 2xx |
| `burst` | Each event as 5 concurrent copies released together (starts within 50 ms), repeated `--repeat` times (default 10). | 2xx |
| `stale_signature` | Each event signed 10 minutes in the past. | 4xx. A 2xx is the finding `accepts_stale_signature`. |

The seed is `--seed` or a random value, and is always printed. The same seed reproduces the reorder; it does not make a race reproduce, so a rerun is "same sequence, not same outcome".

## `--check file.flow.yaml`

After each fault schedule the flow file runs offline on the embedded engine, with the inputs `event_ids` (array), `event_types` (array) and `schedule` (string) and a cap of 50 HTTP calls. Write assertions on your app, for example `GET /orders` has `$.count equals 1`. A failed assertion is the finding `check_failed` on that schedule. The flow file is compiled and checked before `stripe` starts. A flow that needs Echopoint is refused with exit 2: integration nodes, `module` nodes, `webhook_wait` and `email_wait` nodes, environment or secret variables, and any variable beyond the three inputs.

## Report and exit codes

The default output is a table (schedule, steps, failed steps, finding, p50 and max latency), the seed and the rerun command. `-o json` prints one object on stdout and nothing else:

```json
{"provider":"stripe","seed":7341,"cli_version":"v8.0.0","event_count":2,"event_types":["invoice.paid"],
 "duration_ms":412,"status":"failed","rerun":"echopoint chaos stripe --forward-to http://localhost:3000/webhooks/stripe --seed 7341",
 "schedules":[{"name":"burst","steps":20,"failed_steps":0,"finding":"check_failed"}]}
```

`finding` is one of `none`, `status_failed`, `accepts_stale_signature` and `check_failed`. A step is one HTTP delivery; a burst of 5 copies is 5 steps.

| Exit | Meaning |
| --- | --- |
| 0 | Every schedule passed. |
| 1 | A schedule has a finding. |
| 2 | Usage or environment error: bad target, `stripe` missing, live event, rejected baseline, refused check flow, interrupt. Messages go to stderr and stdout stays empty. |

## What never leaves the machine

Event bodies, event ids, the target URL, check flow text, the signing secret and the app's response text are never printed, logged or written to disk, and nothing is sent to Echopoint unless you pass `--upload`. The secret lives in memory only.

## `--upload`

`--upload` stores the run's summary in your workspace (`POST /chaos-runs`, permission `workspace.flows:execute`) after the local report is printed. It sends exactly the fields of `CreateChaosRunRequest` (`provider`, `seed`, `cli_version`, `event_count`, `event_types`, `duration_ms`, `status`, `schedules`): counts, Stripe event types, schedule names and findings. `rerun` is not sent. The API refuses any other field and any body over 16 KB.

- Without a signed-in session (or API key), the run still happens and prints its report, then the command exits 2 with `sign in with 'echopoint auth login' to upload`.
- On success the stored run id is printed on stderr (stdout stays the report).
- An upload failure prints a warning on stderr and keeps the run's own exit code (0 or 1).
- Random seeds are below 2^53 so they survive a JSON number in JavaScript; `--seed` accepts any int64.

The `Summary` struct in `internal/chaos/report.go` is both the `-o json` output and the upload source; `uploader` in `internal/commands/chaos.go` maps it to the generated request.

## Limits

- Stripe only, test mode only, one window per run, no replay and no capture file.
- Another `stripe listen` forwarding to your app delivers every event twice; the command prints a warning and does not look for such a process.
- A shared Stripe test account can put a teammate's events into the window; use `--events` and one sandbox per developer.
- An `https` target needs a certificate the CLI trusts.
- Real Stripe end to end is not covered by automated tests: they use a fake Stripe CLI.
