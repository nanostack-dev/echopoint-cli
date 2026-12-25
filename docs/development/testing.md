# Testing

```sh
go test -race ./...
golangci-lint run
./action-tests/run_tests.sh
```

The Go workflow runs lint, race-enabled tests and cross-platform builds in parallel ([how it stays fast](ci.md)). Action shell tests need Bats and are a separate local verification; the Go workflow does not run them. The [Action sandbox workflow](../../.github/workflows/action-sandbox.yml) is an explicit live Action exercise, not unit coverage.

New command leaves need examples, help-group registration and convention tests. Process tests use `runCLI` in [testmain_test.go](../../internal/commands/testmain_test.go), which builds the binary once. Flow-run and Action contract changes must pass [golden fixtures](../../internal/commands/flow_run_golden_test.go) and Action tests. API changes must validate an end-to-end supported CLI configuration flow against the matching API; report credentials/target limitations separately from local checks.

Product administration is browser-panel-only. For these routes, verify the commands
are unavailable instead of adding a configuration workflow: the administration process
tests check unavailable commands, zero outbound requests for rejected calls, and a
successful ordinary flow call.

The [CI workflow](../../.github/workflows/go.yml) uses path filters, so documentation-only PRs may have no Go checks. Check local Markdown links, command provenance and `git diff --check` for documentation changes.

The [PR body lint](../../.github/workflows/pr-body-lint.yml) fails a pull request whose description uses a closing keyword (`fix`, `close`, `resolve`) on an issue or pull request reference: merging would close that item, even in another repository. Cite other items with "see"; editing the description re-runs the check.

Pull-request checks run for every target branch, including intermediate `gh stack`
branches. This validates each stack entry before it is ready for review; publishing
and deployment remain restricted by their existing workflow conditions.
