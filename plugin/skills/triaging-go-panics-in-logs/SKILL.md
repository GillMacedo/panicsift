---
name: triaging-go-panics-in-logs
description: Finds and groups Go panics, fatal errors (such as concurrent map writes), panics recovered by net/http, and crash exits in service logs, kubectl logs, CRI or Docker container logs, journalctl output and go test output, then reads the code at each location. Use when a Go service is in CrashLoopBackOff, restarts, returns 502s or connection resets with nothing in the handler logs, when the user shares logs with "panic:", "fatal error:" or "http: panic serving", or asks whether a deploy added new crashes.
---

# Triaging Go panics in logs

A Go service's crashes hide in its logs: a panic in a handler is recovered by net/http and logged as plain text between JSON lines, the client just sees a reset connection, and the same crash repeats on every pod. Group them first with the bundled tool. It only reads text and needs Go installed.

## Get the logs

If the user has a log file or pasted output, save it to a file and use that. Otherwise, with their permission, export logs read-only. Prefer these flags, because the pod name and time of each line help:

    kubectl logs -l app=NAME --all-containers --prefix --timestamps --since=2h --max-log-requests=20 > /tmp/now.log
    kubectl logs POD --previous --timestamps > /tmp/previous.log

`--previous` shows the run that crashed, which is where an unrecovered panic is. Container log files from a node (CRI format, `/var/log/pods/...`), Docker `json-file` logs, `journalctl -u UNIT -o json`, `go test` and `go test -json` output work too.

## Run the tool

    sh "${CLAUDE_PLUGIN_ROOT}/scripts/run.sh" /tmp/now.log

It prints each distinct crash once: how many times it happened, whether it ended the process, the message, the first frame from the program's code (`at`) and its callers (`via`), the pods, the time range, and the log line of the first one (`first at FILE:LINE`). Add `-json` for structured output. To look only at the time around a deploy, add `-since` and `-until` with RFC 3339 times.

To check a deploy, export logs from before and after it and compare. Crashes are matched by kind, message and the two top code frames, so line shifts don't make an old crash look new:

    sh "${CLAUDE_PLUGIN_ROOT}/scripts/run.sh" -base /tmp/before.log /tmp/after.log

Exit codes: 0 done, 1 crashes found (or new ones with `-base`) when `-fail` is set, 2 bad usage or a file it can't open, 3 an input that can't be trusted. With exit 3, tell the user what was wrong with the input (empty, cut off, binary, a failed `kubectl` command, compiler errors instead of a run) and get a good log. Never report "no crashes" from an exit 3 run. For plain program output with no timestamps or levels, it asks for `-text`; pass it only when the user confirms the file is the program's output.

## Check each crash in the code

1. Open the `at` location, and the `via` callers when the cause is passed in. Say which value was nil, which index was out of range, or which map was shared, and why it can be that way.
2. For `recovered by net/http`, say which route reaches the handler. The process kept running, so these show as 502s or resets at the proxy rather than restarts. A client may retry, so counts can be higher than the number of bad requests.
3. For `concurrent map writes` and other fatal errors, `recover` can't help. Look for the missing lock, and suggest `go test -race` on the package.
4. For `exit` and `fatal log` findings there is no stack. Use the message to find the `log.Fatal`, `os.Exit` or logger call.
5. If a group says it was cut off, open the log at `first at` and read what is there before drawing conclusions.

## Report

1. List crashes worst first: those that ended the process, then by count. Give the message, `file:line`, pods and time range.
2. Propose the smallest fix in the project's style, such as a nil check that returns 404, a bounds check, or a mutex the type already has.
3. With `-base`, separate new crashes from old ones. "Not seen" only means the after log didn't show it, which may be less traffic or a shorter window.

## Don't

- Don't edit code unless the user asks.
- Don't restart, scale or delete anything in the cluster.
- Don't say a service has no crashes because a log shows none. Logs can rotate, `kubectl logs` shows only the current and previous container, and a pod killed for memory (OOMKilled) or by a failed liveness probe leaves no panic in its log. Check `kubectl get pod -o yaml` for `lastState` when restarts don't match the crashes found.
