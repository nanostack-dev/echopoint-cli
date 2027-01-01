# CI: how `go.yml` stays fast

[`go.yml`](../../.github/workflows/go.yml) checks every pull request that touches Go, and every such push to `main`, with three jobs side by side: Lint, Test (`-race`, coverage) and Build (the five platforms GoReleaser ships). [`release.yml`](../../.github/workflows/release.yml) publishes and does not wait for them, so merge only when all three are green.

## Times

Measured 2026-12-25 on hosted runners. Before is the median over 30 days.

| Run | Before | Now |
| --- | --- | --- |
| Pull request, `internal/api` changed, dependencies cached | 199 s | 72 s |
| Pull request, nothing changed | 199 s | 58 s |
| Pull request, no cache at all | not measured | about 190 s |
| Release job | 182 s | 31 s (snapshot build, nothing published) |

The tests of `internal/commands` set the floor: they start the built CLI many times and take about 35 s.

## Why it is built this way

- **Each job has its own cache** of modules, Go's build cache and golangci-lint's cache ([`go-cache-restore`](../../.github/actions/go-cache-restore/action.yml), [`go-cache-save`](../../.github/actions/go-cache-save/action.yml)). Before, all jobs shared one `setup-go` cache, which lacked most of what the other platforms and the release compile.
- **The key is the hash of `go.mod` and `go.sum`.** `main` saves one set per dependency change, about 0.7 GB of the 10 GB GitHub keeps per repository. A pull request saves only when nothing matched. This repository's own packages compile on every run, which costs seconds.
- **One Build job for all platforms.** It takes 27 to 44 s with its cache; each of the five separate jobs took about 50 s. The release job restores the same cache, so keep `CGO_ENABLED=0`, the platforms and the runner type the same in both.
- **`-count=1` on the tests.** A restored build cache also holds test results, and Go would replay a pass.
- **The restore step resets `trim.txt`.** Go deletes cache entries unused for 5 days when its last cleanup is over a day old. In an older restored cache that is everything the first `go` command did not touch.
- **`ubuntu-24.04-arm`** runners are free for public repositories and compile faster. The tests stay on x64: `TestFindAssetMatchesPlatform` lists no `linux/arm64` asset.

## Changing it

- A new job that compiles something different needs its own cache name.
- To drop all caches, raise `go-v1` in both keys of `go-cache-restore`.
- To measure a code change, push a temporary commit that adds an exported function to `internal/api`, read the job times and revert it. A rerun of the same commit only shows the floor.
