# Changelog

All notable changes are documented here, in [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) format. This project uses [Semantic Versioning](https://semver.org/).

## [Unreleased]
### Added
- `-since` and `-until` count only the crashes inside a time window, keep crashes with no timestamp, and say which window was used

## [0.1.0] - 2026-12-07
### Added
- Finds Go panics, fatal errors, fatal signals, test timeouts, panics recovered by net/http, stacks logged by recovery middleware, fatal-level log lines and non-zero exits in a log
- Groups repeats by kind, message with numbers and addresses removed, and the two top frames from the program's code, with counts per pod or source and the time range
- Reads plain output, kubectl `--prefix` and `--timestamps`, `docker compose logs`, CRI container log files, Docker `json-file` logs, `go test -json`, `journalctl -o json` and JSON lines from structured loggers, and keeps interleaved pods apart
- `-base` compares two sets of logs and shows new crashes, ones still there, and ones not seen
- Reports failed `go test` runs, `signal: killed` and race detector exits, so a failed run with no panic is never clean
- Exit code 3 for input that can't be trusted: empty, binary, cut off, compiler errors, a failed log export command, or Go stack lines behind a prefix it can't read
- `-fail`, `-json` and `-text` options
- Claude Code plugin with the `triaging-go-panics-in-logs` skill
