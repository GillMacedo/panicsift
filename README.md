# panicsift: find and group Go panics in Kubernetes and CI logs

[![CI](https://github.com/GillMacedo/panicsift/actions/workflows/ci.yml/badge.svg)](https://github.com/GillMacedo/panicsift/actions/workflows/ci.yml) [![MIT license](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

**A Claude Code skill and Go CLI for teams running Go services. It reads `kubectl logs`, container log files, Docker logs, journald and `go test` output, finds every panic, fatal error like `concurrent map writes`, panic recovered by net/http and crash exit, and groups repeats into one entry with the code location, pods, count and time range. It can also compare logs from before and after a deploy.**

When a Go service misbehaves, its crashes are spread across pods and buried in other output. A panic in an HTTP handler doesn't restart the pod: net/http recovers it, writes `http: panic serving` and a stack trace as plain text to stderr between your JSON log lines, and drops the connection, so the client or load balancer sees a reset or a 502. The same panic repeats on every pod, and a `fatal error: concurrent map writes` that does restart the pod is one stack among hundreds of lines. People grep for `panic:` and read stacks one at a time.

`panicsift` reads the whole log, keeps each pod's lines apart when `kubectl logs -l` interleaves them, and prints each distinct crash once, worst first. The skill then has Claude open the code at each location and explain the cause. If the input is empty, cut off, binary, a failed build or a failed `kubectl` command, it says so and exits 3 rather than reporting no crashes.

## What you can ask Claude

- "Our Go pods are in CrashLoopBackOff. Here are the logs. What's crashing?"
- "We get 502s from the load balancer but nothing in our handler logs. Is something panicking?"
- "Did yesterday's deploy add any new panics?"
- "Group the panics in this CI log and tell me which to fix first."

## Install

As a Claude Code plugin:

    claude plugin marketplace add GillMacedo/panicsift
    claude plugin install panicsift@panicsift-marketplace

Or as a CLI with Go 1.22 or newer. It has no dependencies:

    kubectl logs -l app=api --prefix --timestamps --since=1h | go run github.com/GillMacedo/panicsift/plugin/scripts@v0.1.0

From a clone, use `go run ./plugin/scripts`, or `sh plugin/scripts/run.sh` from any folder.

## Example

`examples/programs` has a made-up order API with three bugs left in. `cmd/drive` ran three copies of it as pods, sent them traffic, and saved their output as `kubectl logs --prefix --timestamps` would print it. From a clone of this repo:

    $ go run ./plugin/scripts examples/logs/orders-v1.log
    44 crashes in 3 groups (1377 lines read, 3 sources, 2026-12-07 17:03:25 to 2026-12-07 17:03:26).

    1. 1x  panic: the process exited
       runtime error: index out of range [2] with length 2
       at   main.(*server).importWorker (example.com/orders/cmd/orders/main.go:84)
       in   pod/orders-7d4b9c-2xkqp/orders (1)
       when 2026-12-07 17:03:26
       first at examples/logs/orders-v1.log:1147

    2. 1x  fatal error: the process exited, and recover can't catch this
       concurrent map writes
       at   main.(*server).count (example.com/orders/cmd/orders/main.go:57)
       via  main.(*server).stats (example.com/orders/cmd/orders/main.go:65)
       via  main.accessLog.func1 (example.com/orders/cmd/orders/main.go:99)
       in   pod/orders-7d4b9c-h8zvn/orders (1)
       when 2026-12-07 17:03:26
       first at examples/logs/orders-v1.log:1343

    3. 42x  panic recovered by net/http: that request failed, the process kept running
       runtime error: invalid memory address or nil pointer dereference
       at   main.(*server).total (example.com/orders/cmd/orders/main.go:61)
       via  main.(*server).getOrder (example.com/orders/cmd/orders/v1.go:25)
       via  main.accessLog.func1 (example.com/orders/cmd/orders/main.go:99)
       in   pod/orders-7d4b9c-2xkqp/orders (14), pod/orders-7d4b9c-h8zvn/orders (14), pod/orders-7d4b9c-m5tqr/orders (14)
       when 2026-12-07 17:03:25 to 2026-12-07 17:03:26
       first at examples/logs/orders-v1.log:22

The nil pointer in `total` happened 42 times across all three pods, and none of them restarted for it. The worker panic and the map crash each killed one pod. Version 2 fixes the nil order and adds a paging bug. Compare the logs from before and after:

    $ go run ./plugin/scripts -base examples/logs/orders-v1.log examples/logs/orders-v2.log
    44 crashes in 3 groups (283 lines read, 3 sources, 2026-12-07 17:03:27 to 2026-12-07 17:03:28). New since base: 1. Still there: 2. Not seen: 1.

    NEW since the base log:

    1. 42x  panic recovered by net/http: that request failed, the process kept running
       runtime error: slice bounds out of range [70:25]
       at   main.(*server).listOrders (example.com/orders/cmd/orders/v2.go:40)
       via  main.accessLog.func1 (example.com/orders/cmd/orders/main.go:99)
       in   pod/orders-7d4b9c-2xkqp/orders (14), pod/orders-7d4b9c-h8zvn/orders (14), pod/orders-7d4b9c-m5tqr/orders (14)
       when 2026-12-07 17:03:27 to 2026-12-07 17:03:28
       first at examples/logs/orders-v2.log:26

    STILL THERE:

    1. 1x (base 1x)  panic: the process exited
       runtime error: index out of range [2] with length 2
       at   main.(*server).importWorker (example.com/orders/cmd/orders/main.go:84)
       in   pod/orders-7d4b9c-2xkqp/orders (1)
       when 2026-12-07 17:03:28
       first at examples/logs/orders-v2.log:181

    2. 1x (base 1x)  fatal error: the process exited, and recover can't catch this
       concurrent map writes
       at   main.(*server).count (example.com/orders/cmd/orders/main.go:57)
       via  main.(*server).stats (example.com/orders/cmd/orders/main.go:65)
       via  main.accessLog.func1 (example.com/orders/cmd/orders/main.go:99)
       in   pod/orders-7d4b9c-h8zvn/orders (1)
       when 2026-12-07 17:03:28
       first at examples/logs/orders-v2.log:245

    NOT SEEN in these logs, which doesn't prove a fix if the logs cover less time or traffic:
      42x in base  recovered by net/http: runtime error: invalid memory address or nil pointer dereference  at main.(*server).total

A log with no crashes prints one line:

    $ go run ./plugin/scripts examples/logs/healthy.log
    No Go panics, fatal errors or crash exits found. 80 lines read, 2 sources, 2026-12-07 17:03:28 to 2026-12-07 17:03:29.

`go test -json` output works too, and a program that exits through `log.Fatal` is reported with its last message, since that's a crash with no stack:

    $ go run ./plugin/scripts examples/logs/test-panic.json
    1 crash in 1 group (24 lines read, 2026-12-07 17:03:29 to 2026-12-07 17:03:29).

    1. 1x  panic: the process exited
       runtime error: index out of range [4] with length 3
       at   example.com/orders/pricing.Discount (example.com/orders/pricing/pricing.go:7)
       via  example.com/orders/pricing.TestDiscountLarge (example.com/orders/pricing/crash_test.go:9)
       in   example.com/orders/pricing (1)
       when 2026-12-07 17:03:29
       first at examples/logs/test-panic.json:5

    $ go run ./plugin/scripts examples/logs/configcheck.log
    1 crash in 1 group (2 lines read, 2026-12-07 17:03:29 to 2026-12-07 17:03:29).

    1. 1x  non-zero exit with no panic
       config: ORDERS_DATABASE_URL is not set
       when 2026-12-07 17:03:29
       first at examples/logs/configcheck.log:2

## Usage

    panicsift [-fail] [-json] [-text] [-since TIME] [-until TIME] [-base FILE]... [FILE ...]

- With no FILE, or with `-`, it reads stdin. Several files are read as one set, and each crash shows which file and pod it came from.
- **Formats:** plain program output, `kubectl logs` with `--prefix` and `--timestamps`, `docker compose logs`, CRI container log files from a node (`/var/log/pods/...`, with split lines joined), Docker `json-file` logs, `go test` and `go test -json` output, `journalctl -o json`, and JSON lines from structured loggers such as slog when a field holds a Go stack.
- `-base FILE` compares with a log from before a change. It can be given more than once. Crashes are matched by kind, message and the two top functions from your code, ignoring line numbers.
- `-fail` exits 1 when crashes are found, or with `-base` when new ones are found. Without it, the exit code is 0 when the input could be read.
- `-since` and `-until` take RFC 3339 times, such as `2026-12-07T17:00:00Z`, and count only the crashes inside that window, both ends included, for a look around a deploy. Crashes with no timestamp can't be placed, so they are kept, and the summary says which window was used, how many crashes it skipped and how many had no timestamp. With `-base`, the window applies to the logs under test, not the base logs.
- `-json` prints the full result. `-text` accepts plain output with no timestamps or log levels.
- Exit code 2 means bad usage or a file it couldn't open. **Exit code 3 means an input can't be trusted**, with or without `-fail`: it's empty, binary, cut off mid-line or mid-stack, holds compiler or vet errors, a `go test` build failure or a `go` command that couldn't load the program, holds an error from `kubectl`, `docker`, `journalctl`, `aws` or `gcloud`, has Go stack lines behind a line prefix it can't read, or doesn't look like a log. It prints what's wrong and no verdict, and with `-base` it compares nothing.

## What it finds

| Kind | From | Ends the process |
|---|---|---|
| panic | `panic: ...` with a stack, including `[recovered]` chains | yes |
| fatal error | `fatal error: ...`, such as concurrent map writes, deadlock or stack overflow | yes |
| fatal signal | `SIGQUIT: quit` and other `SIGxxx: ...` dumps | yes |
| test timeout | `panic: test timed out after ...`, with the running tests | yes |
| recovered by net/http | `http: panic serving ADDR: ...`, as text or inside a JSON log field | no |
| recovered panic | a stack printed after a line that mentions a panic, or lines like `recovered from panic` | no |
| exit | `exit status N` with no panic, shown with the line before it, `signal: killed` from `go run` or `go test`, and the race detector's `Found N data race(s)` | yes |
| fatal log | JSON, logfmt or klog lines at fatal level, as zap, logrus and klog write them | yes |
| test failure | `--- FAIL` and `FAIL` package lines from `go test`, plain or `-json` | yes |

The location is the first frame outside the Go standard library, below the `panic` call when the standard library recovered it. Numbers and addresses in messages are ignored when grouping, so `index out of range [5]` and `[9]` in the same function are one group.

## Limits

- **No crash in a log isn't proof of no crash.** A pod killed for memory (OOMKilled) or by a failed liveness probe writes no panic. `kubectl logs` shows only the current and previous container, and logs rotate. Check the pod's `lastState` when restarts don't match.
- **A log cut exactly between two lines looks complete.** Cuts mid-line, mid-stack and in split container lines are caught.
- **Plain text with `-text` is taken at its word.** A program that prints one line and exits 1 leaves nothing to find unless the log has its `exit status` line.
- **`GOTRACEBACK=none`** prints a panic with no stack. That looks the same as a cut-off crash, so it exits 3. Run with the default setting to get locations.
- **Framework recovery formats** like gin's Recovery and chi's Recoverer print their own stack format. They show up as a recovered panic line with no code location.
- **Counts are what the log shows.** A client may retry a request that got a reset connection, so one bad request can panic twice. That happens in the example logs.
- **The location is a frame, not a diagnosis.** A nil value often comes from a caller. The skill has Claude read the code.
- Logs hold paths, function names and sometimes request data. `panicsift` reads them locally and never uses the network, but Claude sends what it reads to its model.

## FAQ

**How do I find panics in Kubernetes pod logs?** Run `kubectl logs -l app=NAME --prefix --timestamps --since=2h | panicsift`. For a pod that restarted, add `kubectl logs POD --previous`, which holds the crash.

**What does `http: panic serving` mean in Go?** A handler panicked, and net/http's server recovered it, logged the stack and closed the connection. The process keeps running, so it shows up as 502s or connection resets, not restarts.

**Why does `fatal error: concurrent map writes` crash even with recover?** It's a fatal error, not a panic, and Go doesn't let `recover` catch it. Find the map written from more than one goroutine and guard it with a mutex. `go test -race` finds these too.

**How do I know if a deploy added new panics?** Save logs from before and after it and run `panicsift -base before.log after.log`. New crashes are listed first. Ones missing afterwards are "not seen", which isn't proof of a fix.

**Does it work with structured JSON logs?** Yes, when the stack is in a field, as when http.Server's error log is sent through slog. Unrecovered panics bypass your logger and go to stderr as plain text, which it also reads.

**Is it an MCP server?** No. It's a skill with Go source and a CLI, so Go is all it needs.

## Tested on

- **Real crash output** from the programs in `examples/programs`, built with Go 1.27.4 and Go 1.22.12 on Linux arm64: unrecovered panics in main and in goroutines, `[recovered]` chains, panics recovered by net/http as plain text and inside slog JSON, concurrent map writes, deadlock, stack overflow with its `runtime stack:` section, a SIGQUIT dump, a test panic and a test timeout in plain and `-json` output, and `log.Fatal`. `examples/logs/README.md` lists how each was made.
- **Healthy runs stay quiet:** two pods of the fixed service under normal traffic, and a passing `go test -v` run, each print only "No Go panics".
- **Bad input exits 3:** every example log cut in half, empty and blank files, random bytes, random text, a real failed `go build`, a `go test` build failure, `kubectl` and `journalctl` errors, broken Docker JSON and a CRI split line with no end, each on its own and on either side of `-base`, with and without `-fail`. These are unit tests in `plugin/scripts`.
- **Failed runs that once came back clean:** an independent pass tried to fool the tool and found failing tests with no `exit status` line, `signal: killed`, a `go test` build header with a suffix, module errors, a kubelet log error, ANSI colors and indented lines. Each is fixed and kept as a test, with the real output in `plugin/scripts/testdata`.
- **Integration tests** in `tests/` build the examples, crash them fresh and check the result, including a failed build and a healthy run.

Not tested: zap, logrus, klog and journalctl output from the real libraries and tools (unit tests use hand-written lines in their formats, and the same goes for the `docker`, `aws` and `gcloud` error lines), logs exported from a real cluster (the kubectl, CRI and Docker wrappers in the examples were added by `cmd/drive` following those formats), logs from third-party services, Windows and macOS, a fresh Claude session using the skill, and `go run ...@v0.1.0`, which needs the published tag.

## Contributing

Contributions are welcome, from people and from people working with AI agents. See [CONTRIBUTING.md](CONTRIBUTING.md). Good first issues are [listed here](https://github.com/GillMacedo/panicsift/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22).

### How pull requests work

1. **Open a PR.** Fork the repo, work on a branch, and keep it to one change. Write a title that says what changes for users, because it becomes the changelog line: `feat:` goes under Added and `fix:` under Fixed.
2. **Automatic check.** Code changes need tests, and `make test` must pass. Changes over 30 lines need a linked open issue (`Closes #<number>`), and a PR can have at most 800 changed lines. If something is missing, a comment tells you what to fix.
3. **Review.** Claude reviews each PR automatically. Code PRs also get a security review and are tested in a sandbox. The review then merges the PR or asks for changes, and a small problem may become a follow-up issue instead. A PR with no new commit 14 days after a change request is closed, and you can reopen it. PRs that change CI, agent settings, npm or Python dependencies, vendored code or build files can't be merged this way, and a comment says so. The same goes for anything the security review doesn't clear.
4. **Release.** A merge that changes what users install becomes a new version within about two hours, with a GitHub Release and, if the project has one, its npm package. Docs and CI changes wait for the next release.

## AI disclosure

This project was largely generated with Claude Code and reviewed by its maintainer.

## About me

I'm Giulliano Macedo, and I build developer tools at GoTech Solutions. Follow along or get in touch:

- GitHub: [GillMacedo](https://github.com/GillMacedo)
- LinkedIn: [giulliano](https://www.linkedin.com/in/giulliano/)
- X: [@giumacedo](https://x.com/giumacedo)

If `panicsift` turned a log full of stacks into a short list, a star helps others find it.

---

Built by [Giulliano Macedo](https://github.com/GillMacedo), GoTech Solutions · [LinkedIn](https://www.linkedin.com/in/giulliano/) · [X](https://x.com/giumacedo)
