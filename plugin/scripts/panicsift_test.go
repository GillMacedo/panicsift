package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const logs = "../../examples/logs"

func runTool(t *testing.T, stdin string, args ...string) (string, int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(args, strings.NewReader(stdin), &out, &errOut)
	return out.String() + errOut.String(), code
}

func report(t *testing.T, stdin string, args ...string) (*Report, int) {
	t.Helper()
	out, code := runTool(t, stdin, append([]string{"-json"}, args...)...)
	var r Report
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("bad JSON (%v): %s", err, out)
	}
	return &r, code
}

func logPath(name string) string { return filepath.Join(logs, name) }

func readLog(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(logPath(name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func findGroup(r *Report, kind, msgPart string) *Group {
	for _, g := range r.Groups {
		if g.Kind == kind && strings.Contains(g.Message, msgPart) {
			return g
		}
	}
	return nil
}

// The three bugs of orders v1, in every log format the example run wrote.
func TestOrdersV1AllFormats(t *testing.T) {
	cases := []struct {
		file     string
		groups   int
		httpN    int
		mapCrash bool
	}{
		{"orders-v1.log", 3, 42, true},
		{"orders-v1-cri.log", 2, 14, false},
		{"orders-v1-docker.log", 2, 14, false},
		{"orders-v1-plain.log", 2, 14, false},
		{"go1.22/orders-v1.log", 3, 42, true},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			r, code := report(t, "", logPath(c.file))
			if code != exitOK || !r.Trusted {
				t.Fatalf("code %d trusted %v: %+v", code, r.Trusted, r.Inputs)
			}
			if len(r.Groups) != c.groups {
				t.Fatalf("got %d groups, want %d: %+v", len(r.Groups), c.groups, r.Groups)
			}
			h := findGroup(r, kindHTTP, "nil pointer dereference")
			if h == nil || h.Count != c.httpN || h.At == nil || h.At.Func != "main.(*server).total" {
				t.Fatalf("net/http group wrong: %+v", h)
			}
			if h.EndsProcess {
				t.Error("a panic recovered by net/http doesn't end the process")
			}
			p := findGroup(r, kindPanic, "index out of range [2] with length 2")
			if p == nil || p.At == nil || p.At.Func != "main.(*server).importWorker" || !p.EndsProcess {
				t.Fatalf("worker panic wrong: %+v", p)
			}
			if r.Groups[0].EndsProcess != true {
				t.Error("crashes that end the process should come first")
			}
			m := findGroup(r, kindFatal, "concurrent map writes")
			if (m != nil) != c.mapCrash {
				t.Fatalf("concurrent map writes group: %+v", m)
			}
			if m != nil && (m.At == nil || m.At.Func != "main.(*server).count") {
				t.Fatalf("map crash at %+v", m.At)
			}
		})
	}
}

func TestKubectlSourcesAndTimes(t *testing.T) {
	r, _ := report(t, "", logPath("orders-v1.log"))
	h := findGroup(r, kindHTTP, "nil pointer")
	if len(h.Sources) != 3 {
		t.Fatalf("want 3 pods, got %v", h.Sources)
	}
	for src, n := range h.Sources {
		if !strings.HasPrefix(src, "pod/orders-7d4b9c-") || n != 14 {
			t.Errorf("source %q: %d", src, n)
		}
	}
	if h.FirstSeen == "" || h.LastSeen < h.FirstSeen {
		t.Errorf("times: %q %q", h.FirstSeen, h.LastSeen)
	}
}

// v2 logs recovered panics through slog, so the stack is inside JSON "msg".
func TestOrdersV2JSONMessages(t *testing.T) {
	r, _ := report(t, "", logPath("orders-v2.log"))
	g := findGroup(r, kindHTTP, "slice bounds out of range")
	if g == nil || g.Count != 42 || g.At == nil || g.At.Func != "main.(*server).listOrders" || g.At.Line == 0 {
		t.Fatalf("slog group wrong: %+v", g)
	}
	if findGroup(r, kindHTTP, "nil pointer") != nil {
		t.Error("v2 fixed the nil pointer")
	}
}

func TestCompare(t *testing.T) {
	r, code := report(t, "", "-base", logPath("orders-v1.log"), logPath("orders-v2.log"))
	if code != exitOK {
		t.Fatalf("exit %d", code)
	}
	if r.New != 1 || len(r.NotSeen) != 1 || len(r.Groups) != 3 {
		t.Fatalf("new %d, not seen %d, groups %d", r.New, len(r.NotSeen), len(r.Groups))
	}
	for _, g := range r.Groups {
		want := "still there"
		if strings.Contains(g.Message, "slice bounds") {
			want = "new"
		}
		if g.Status != want {
			t.Errorf("%s: status %q, want %q", g.Message, g.Status, want)
		}
	}
	if _, code := runTool(t, "", "-fail", "-base", logPath("orders-v1.log"), logPath("orders-v2.log")); code != exitFound {
		t.Errorf("-fail with a new crash: exit %d", code)
	}
	if _, code := runTool(t, "", "-fail", "-base", logPath("orders-v2.log"), logPath("orders-v2.log")); code != exitOK {
		t.Errorf("-fail with nothing new: exit %d", code)
	}
	out, _ := runTool(t, "", "-base", logPath("orders-v1.log"), logPath("orders-v2.log"))
	if !strings.Contains(out, "doesn't prove a fix") {
		t.Errorf("gone crashes must not be called fixed:\n%s", out)
	}
}

func TestHealthyStaysQuiet(t *testing.T) {
	for _, f := range []string{"healthy.log", "test-pass.log"} {
		for _, args := range [][]string{{logPath(f)}, {"-fail", logPath(f)}} {
			out, code := runTool(t, "", args...)
			if code != exitOK || !strings.HasPrefix(out, "No Go panics") {
				t.Errorf("%v: exit %d\n%s", args, code, out)
			}
		}
	}
}

func TestCrashKinds(t *testing.T) {
	cases := []struct {
		file, kind, msg, at string
	}{
		{"kinds/nil.log", kindPanic, "nil pointer dereference", "main.main"},
		{"kinds/repanic.log", kindPanic, "first failure -> then panic: cleanup failed after: first failure", "main.main.func1"},
		{"kinds/deadlock.log", kindFatal, "all goroutines are asleep - deadlock!", "main.main"},
		{"kinds/stackoverflow.log", kindFatal, "stack overflow", "main.main.func2"},
		{"kinds/sigquit.log", kindSignal, "SIGQUIT: quit", ""},
		{"kinds/test-timeout.log", kindTimeout, "test timed out after 1s", ""},
		{"go1.22/nil.log", kindPanic, "nil pointer dereference", "main.main"},
		{"go1.22/repanic.log", kindPanic, "first failure -> then panic: cleanup failed after: first failure", "main.main.func1"},
		{"go1.22/deadlock.log", kindFatal, "deadlock!", "main.main"},
		{"test-panic.log", kindPanic, "index out of range [4] with length 3", "example.com/orders/pricing.Discount"},
		{"test-panic.json", kindPanic, "index out of range [4] with length 3", "example.com/orders/pricing.Discount"},
		{"configcheck.log", kindExit, "config: ORDERS_DATABASE_URL is not set", ""},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			r, code := report(t, "", "-text", logPath(c.file))
			if code != exitOK || !r.Trusted || len(r.Groups) != 1 {
				t.Fatalf("exit %d trusted %v groups %+v inputs %+v", code, r.Trusted, r.Groups, r.Inputs)
			}
			g := r.Groups[0]
			if g.Kind != c.kind || !strings.Contains(g.Message, c.msg) {
				t.Fatalf("got %s %q", g.Kind, g.Message)
			}
			if c.at != "" && (g.At == nil || g.At.Func != c.at) {
				t.Fatalf("at %+v, want %s", g.At, c.at)
			}
			if _, code := runTool(t, "", "-fail", "-text", logPath(c.file)); code != exitFound {
				t.Errorf("-fail exit %d", code)
			}
		})
	}
	r, _ := report(t, "", logPath("kinds/test-timeout.log"))
	if len(r.Groups) != 1 || len(r.Groups[0].Tests) != 1 || r.Groups[0].Tests[0] != "TestSlowSync" {
		t.Errorf("running tests: %+v", r.Groups)
	}
}

// Every input that can't be trusted must exit 3, with or without -fail,
// and never print a clean result.
func TestUntrustedInputs(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	rnd := rand.New(rand.NewSource(1))
	garbage := make([]byte, 4096)
	rnd.Read(garbage)
	var words strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&words, "%x qwe%d zzk\n", rnd.Int63(), i)
	}
	plain := readLog(t, "orders-v1-plain.log")
	idx := strings.Index(plain, "panic: runtime error: index")
	files := map[string]string{
		"empty":          write("empty.log", ""),
		"blank":          write("blank.log", "\n \n\t\n"),
		"garbage":        write("garbage.bin", string(garbage)),
		"garbage-nl":     write("garbage-nl.bin", string(garbage)+"\n"),
		"words":          write("words.txt", words.String()),
		"build-failed":   logPath("build-failed.log"),
		"kubectl-error":  write("kubectl.log", "Error from server (BadRequest): previous terminated container \"orders\" in pod \"orders-7d4b9c-2xkqp\" not found\n"),
		"kubectl-refuse": write("refused.log", "The connection to the server localhost:8080 was refused - did you specify the right host or port?\n"),
		"header-only":    write("header.log", plain[:idx]+"panic: runtime error: index out of range [2] with length 2\n"),
		"mid-frame":      write("midframe.log", plain[:idx]+"panic: runtime error: index out of range [2] with length 2\n\ngoroutine 7 [running]:\nmain.(*server).importWorker(0x29bd2ec742c0)\n"),
		"cri-partial":    write("cri.log", "2026-12-07T17:01:04.725101795Z stderr F starting\n2026-12-07T17:01:04.725101795Z stderr P panic: runtime error: ind\n"),
		"docker-broken":  write("docker.log", "{\"log\":\"starting\\n\",\"stream\":\"stdout\",\"time\":\"2026-12-07T17:01:04Z\"}\n{\"log\":\"panic: runtime er\n{\"log\":\"ok\\n\",\"stream\":\"stdout\",\"time\":\"2026-12-07T17:01:05Z\"}\n"),
		"go-cmd-failed":  write("gocmd.log", "go: cannot find main module, but found .git/config in /src\n\tto create a module there, run:\n\tgo mod init\n"),
		"test-build":     write("testbuild.log", "# example.com/orders/pricing [example.com/orders/pricing.test]\npricing/pricing_test.go:6:5: undefined: Discountt\nFAIL\texample.com/orders/pricing [build failed]\nFAIL\n"),
		"journal-none":   write("journal.log", "-- No entries --\n"),
		"docker-error":   write("dockererr.log", "Error response from daemon: No such container: orders\n"),
		"aws-error":      write("aws.log", "An error occurred (ResourceNotFoundException) when calling the FilterLogEvents operation: The specified log group does not exist.\n"),
		"gcloud-error":   write("gcloud.log", "ERROR: (gcloud.logging.read) PERMISSION_DENIED: Permission denied for all log views.\n"),
	}
	// Each real log cut in half, mid-line.
	for _, f := range []string{"orders-v1.log", "orders-v1-cri.log", "orders-v1-docker.log", "orders-v1-plain.log", "orders-v2.log", "healthy.log", "test-pass.log", "test-panic.log", "test-panic.json", "configcheck.log", "kinds/nil.log", "kinds/test-timeout.log"} {
		s := readLog(t, f)
		cut := len(s) / 2
		if s[cut-1] == '\n' {
			cut++
		}
		files["cut "+f] = write(strings.ReplaceAll(f, "/", "_")+".cut", s[:cut])
	}
	for name, p := range files {
		for _, args := range [][]string{{p}, {"-fail", p}} {
			out, code := runTool(t, "", args...)
			if code != exitUntrusted {
				t.Errorf("%s %v: exit %d, want %d\n%s", name, args[:len(args)-1], code, exitUntrusted, out)
			}
			if strings.HasPrefix(out, "No Go panics") || !strings.HasPrefix(out, "panicsift can't give a result") {
				t.Errorf("%s: printed a result for untrusted input:\n%s", name, out)
			}
		}
		// The same input on either side of a comparison, with the other side real.
		for _, args := range [][]string{
			{"-base", p, logPath("orders-v2.log")},
			{"-base", logPath("orders-v1.log"), p},
			{"-fail", "-base", p, logPath("healthy.log")},
			{"-fail", "-base", logPath("orders-v1.log"), p},
		} {
			out, code := runTool(t, "", args...)
			if code != exitUntrusted {
				t.Errorf("%s %v: exit %d\n%s", name, args, code, out)
			}
			if strings.Contains(out, "NOT SEEN") || strings.Contains(out, "NEW since") || strings.HasPrefix(out, "No Go panics") {
				t.Errorf("%s %v: compared untrusted input:\n%s", name, args, out)
			}
		}
	}
}

func TestStdinAndUsage(t *testing.T) {
	out, code := runTool(t, readLog(t, "kinds/nil.log"), "-fail")
	if code != exitFound || !strings.Contains(out, "nil pointer") {
		t.Errorf("stdin: %d %s", code, out)
	}
	if _, code := runTool(t, "", "-fail"); code != exitUntrusted {
		t.Errorf("empty stdin: exit %d", code)
	}
	if _, code := runTool(t, "", "/no/such/file.log"); code != exitUsage {
		t.Errorf("missing file: exit %d", code)
	}
	if _, code := runTool(t, "", "-nope"); code != exitUsage {
		t.Errorf("bad flag: exit %d", code)
	}
	if _, code := runTool(t, "", t.TempDir()); code != exitUsage {
		t.Errorf("directory: exit %d", code)
	}
}

// kubectl logs -l interleaves pods line by line. Each pod's crash must still
// be read whole.
func TestInterleavedPods(t *testing.T) {
	a := strings.Split(strings.TrimSuffix(readLog(t, "kinds/nil.log"), "\n"), "\n")
	b := strings.Split(strings.TrimSuffix(readLog(t, "kinds/deadlock.log"), "\n"), "\n")
	var sb strings.Builder
	for i := 0; i < len(a) || i < len(b); i++ {
		if i < len(a) {
			fmt.Fprintf(&sb, "[pod/api-1/api] 2026-12-07T10:00:%02d.000000001Z %s\n", i, a[i])
		}
		if i < len(b) {
			fmt.Fprintf(&sb, "[pod/api-2/api] 2026-12-07T10:00:%02d.000000002Z %s\n", i, b[i])
		}
	}
	r, code := report(t, sb.String())
	if code != exitOK || len(r.Groups) != 2 {
		t.Fatalf("exit %d groups %+v inputs %+v", code, r.Groups, r.Inputs)
	}
	for _, g := range r.Groups {
		if g.At == nil || g.At.Func != "main.main" || g.CutOff != 0 {
			t.Errorf("%+v", g)
		}
	}
}

func TestFatalLogsAndTestFailures(t *testing.T) {
	in := `{"level":"info","ts":1765100000.5,"msg":"starting"}
{"level":"fatal","ts":1765100001.25,"msg":"cannot open database","error":"dial tcp: refused"}
time="2026-12-07T10:00:00Z" level=info msg="starting"
time="2026-12-07T10:00:01Z" level=fatal msg="cannot bind :8080"
I1207 10:00:00.000000       1 main.go:20] starting
F1207 10:00:01.000000       1 main.go:31] leader election lost
`
	r, _ := report(t, in)
	if len(r.Groups) != 3 {
		t.Fatalf("%+v", r.Groups)
	}
	for _, msg := range []string{"cannot open database", "cannot bind :8080", "leader election lost"} {
		if findGroup(r, kindFatalLog, msg) == nil {
			t.Errorf("missing fatal log %q", msg)
		}
	}
	failed := "=== RUN   TestTotal\n    total_test.go:9: got 3, want 4\n--- FAIL: TestTotal (0.00s)\nFAIL\nexit status 1\nFAIL\texample.com/orders\t0.004s\n"
	r, code := report(t, failed, "-fail")
	if code != exitFound || len(r.Groups) != 1 || r.Groups[0].Kind != kindTestFail || !strings.Contains(r.Groups[0].Message, "TestTotal") {
		t.Fatalf("exit %d %+v", code, r.Groups)
	}
}

func TestRecoveryMiddlewareLines(t *testing.T) {
	in := "2026/12/07 10:00:00 [Recovery] 2026/12/07 - 10:00:00 panic recovered:\nGET /orders/1 HTTP/1.1\nHost: localhost\n\nruntime error: index out of range [3] with length 3\n" +
		"2026/12/07 10:00:01 request done\n" +
		`{"level":"error","msg":"recovered from panic","panic":"boom"}` + "\n"
	r, code := report(t, in, "-fail")
	if code != exitFound || len(r.Groups) != 2 {
		t.Fatalf("exit %d %+v", code, r.Groups)
	}
}

// Words like panic in ordinary log lines aren't crashes.
func TestPanicWordsInNormalLines(t *testing.T) {
	in := `{"time":"2026-12-07T10:00:00Z","level":"INFO","msg":"panic button disabled","feature":"fatal error: none"}
2026/12/07 10:00:01 config loaded: on_panic=restart
2026/12/07 10:00:02 retrying after a goroutine exit
level=info msg="exit status 0 from child"
exit status 0
`
	out, code := runTool(t, in, "-fail")
	if code != exitOK || !strings.HasPrefix(out, "No Go panics") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestPlainTextNeedsFlag(t *testing.T) {
	in := "starting worker\nprocessed 10 items\nprocessed 20 items\nstopping\n"
	if _, code := runTool(t, in); code != exitUntrusted {
		t.Errorf("plain text without -text: exit %d", code)
	}
	if out, code := runTool(t, in, "-text"); code != exitOK || !strings.HasPrefix(out, "No Go panics") {
		t.Errorf("plain text with -text: exit %d %s", code, out)
	}
}

// journalctl -o json puts each line in MESSAGE. These records are written
// by hand in that shape, not exported from a real journal.
func TestJournaldJSON(t *testing.T) {
	var sb strings.Builder
	for _, l := range strings.Split(strings.TrimSuffix(readLog(t, "kinds/deadlock.log"), "\n"), "\n") {
		b, _ := json.Marshal(map[string]string{"MESSAGE": l, "_SYSTEMD_UNIT": "orders.service", "__REALTIME_TIMESTAMP": "1765100000000000"})
		sb.Write(b)
		sb.WriteString("\n")
	}
	r, code := report(t, sb.String())
	if code != exitOK || len(r.Groups) != 1 || r.Groups[0].Kind != kindFatal || r.Groups[0].Sources["orders.service"] != 1 || r.Groups[0].FirstSeen == "" {
		t.Fatalf("exit %d %+v", code, r.Groups)
	}
}

func TestComposePrefixAndUnknownPrefix(t *testing.T) {
	plain := readLog(t, "orders-v1-plain.log")
	prefix := func(p string) string {
		var sb strings.Builder
		for _, l := range strings.SplitAfter(plain, "\n") {
			if l != "" {
				sb.WriteString(p + l)
			}
		}
		return sb.String()
	}
	r, code := report(t, prefix("orders-1  | "))
	if code != exitOK || len(r.Groups) != 2 || r.Groups[1].Count != 14 {
		t.Fatalf("compose: exit %d %+v", code, r.Groups)
	}
	// A prefix it doesn't know must not come back clean.
	for _, args := range [][]string{{}, {"-fail"}} {
		out, code := runTool(t, prefix("orders: "), args...)
		if code != exitUntrusted || !strings.Contains(out, "behind a prefix") {
			t.Errorf("unknown prefix %v: exit %d\n%s", args, code, out)
		}
	}
}

// A stack kept in a nested field by a structured logger.
func TestNestedJSONStack(t *testing.T) {
	stack := "panic: boom\n\ngoroutine 7 [running]:\nmain.handle()\n\t/app/main.go:12 +0x1d\n"
	b, _ := json.Marshal(map[string]any{"level": "error", "msg": "worker crashed", "error": map[string]any{"kind": "panic", "detail": stack}})
	r, code := report(t, string(b)+"\n")
	if code != exitOK || len(r.Groups) != 1 || r.Groups[0].At == nil || r.Groups[0].At.Func != "main.handle" {
		t.Fatalf("exit %d %+v", code, r.Groups)
	}
}

func TestDockerSplitLine(t *testing.T) {
	in := `{"log":"panic: runtime error: index out of ","stream":"stderr","time":"2026-12-07T10:00:00Z"}
{"log":"range [5] with length 3\n","stream":"stderr","time":"2026-12-07T10:00:00Z"}
{"log":"\n","stream":"stderr","time":"2026-12-07T10:00:00Z"}
{"log":"goroutine 1 [running]:\n","stream":"stderr","time":"2026-12-07T10:00:00Z"}
{"log":"main.main()\n","stream":"stderr","time":"2026-12-07T10:00:00Z"}
{"log":"\t/app/main.go:9 +0x1d\n","stream":"stderr","time":"2026-12-07T10:00:00Z"}
`
	r, code := report(t, in)
	if code != exitOK || len(r.Groups) != 1 || r.Groups[0].Message != "runtime error: index out of range [5] with length 3" {
		t.Fatalf("exit %d %+v", code, r.Groups)
	}
}

func TestNormalizeGroupsVaryingNumbers(t *testing.T) {
	mk := func(n int) string {
		return fmt.Sprintf("panic: runtime error: index out of range [%d] with length %d\n\ngoroutine %d [running]:\nmain.load(0x%x)\n\t/app/main.go:9 +0x1d\n", n, n-1, n+5, n*77)
	}
	r, _ := report(t, mk(3)+mk(9)+mk(12), "-text")
	if len(r.Groups) != 1 || r.Groups[0].Count != 3 {
		t.Fatalf("%+v", r.Groups)
	}
}

func TestFuncPackage(t *testing.T) {
	cases := map[string]string{
		"net/http.(*conn).serve.func1":            "net/http",
		"main.main":                               "main",
		"example.com/a/b.(*T).M":                  "example.com/a/b",
		"github.com/x/y/v2.F[...]":                "github.com/x/y/v2",
		"internal/runtime/maps.fatal":             "internal/runtime/maps",
		"panic":                                   "",
		"gopkg.in/yaml%2ev3.(*decoder).unmarshal": "gopkg.in/yaml%2ev3",
	}
	for in, want := range cases {
		if got := funcPackage(in); got != want {
			t.Errorf("%s: %q want %q", in, got, want)
		}
	}
	if !isStdFunc("net/http.HandlerFunc.ServeHTTP") || isStdFunc("main.main") || isStdFunc("github.com/a/b.F") {
		t.Error("isStdFunc")
	}
}

// Failed runs that once came back clean. None may exit 0 under -fail, with
// or without -text.
func TestFailedRunsNeverClean(t *testing.T) {
	cases := map[string]int{
		"gt-fail.log":   exitFound,
		"gt-fail.json":  exitFound,
		"gt-kill.log":   exitFound,
		"race.log":      exitFound,
		"ansi.log":      exitFound,
		"bf-stderr.log": exitUntrusted,
		"mod.log":       exitUntrusted,
	}
	for f, want := range cases {
		for _, args := range [][]string{{"-fail"}, {"-fail", "-text"}} {
			out, code := runTool(t, "", append(args, filepath.Join("testdata", f))...)
			if code != want {
				t.Errorf("%s %v: exit %d, want %d\n%s", f, args, code, want, out)
			}
		}
	}
	extra := map[string]string{
		"stat /tmp/m/nosuch: directory not found\n":                                        "go command",
		"[pod/orders-1/app] unable to retrieve container logs for containerd://4f1c2a9e\n": "exported the log failed",
		"v/v.go:3:23: fmt.Printf format %d has arg \"s\" of wrong type string\n":           "vet errors",
	}
	for in, want := range extra {
		out, code := runTool(t, in, "-fail", "-text")
		if code != exitUntrusted || !strings.Contains(out, want) {
			t.Errorf("%q: exit %d\n%s", in, code, out)
		}
	}
	// A passing package resets the state, so only the failing test is reported.
	r, _ := report(t, "ok  \tex.com/m/a\t0.01s\n--- FAIL: TestB (0.00s)\nFAIL\nFAIL\tex.com/m/b\t0.01s\nFAIL\n")
	if len(r.Groups) != 1 || r.Groups[0].Message != "--- FAIL: TestB" {
		t.Errorf("%+v", r.Groups)
	}
}

// -since and -until keep only the crashes inside the window, both ends
// included, and keep crashes with no timestamp.
func TestTimeWindow(t *testing.T) {
	all, _ := report(t, "", logPath("orders-v1.log"))
	r, code := report(t, "", "-since", "2026-12-07T17:03:26Z", logPath("orders-v1.log"))
	if code != exitOK || r.Window == nil || r.Window.From != "2026-12-07T17:03:26Z" || r.Window.To != "" {
		t.Fatalf("code %d window %+v", code, r.Window)
	}
	if r.Crashes+r.Window.Skipped != all.Crashes || r.Window.Skipped == 0 || r.Crashes == 0 {
		t.Fatalf("kept %d skipped %d of %d", r.Crashes, r.Window.Skipped, all.Crashes)
	}
	since, _ := time.Parse(time.RFC3339, "2026-12-07T17:03:26Z")
	for _, g := range r.Groups {
		if first, _ := time.Parse(time.RFC3339Nano, g.FirstSeen); first.Before(since) {
			t.Errorf("group starts before the window: %s %s", g.FirstSeen, g.Message)
		}
	}

	r, _ = report(t, "", "-until", "2026-12-07T17:00:00Z", logPath("orders-v1.log"))
	if r.Crashes != 0 || r.Window.Skipped != all.Crashes {
		t.Fatalf("window before the log: kept %d skipped %d", r.Crashes, r.Window.Skipped)
	}
	out, code := runTool(t, "", "-until", "2026-12-07T17:00:00Z", logPath("orders-v1.log"))
	if code != exitOK || !strings.Contains(out, "found in the time window") || !strings.Contains(out, "44 crashes outside it skipped") {
		t.Errorf("code %d:\n%s", code, out)
	}

	// A window wide enough for the whole log keeps everything, ends included.
	r, _ = report(t, "", "-since", "2026-12-07T17:03:25Z", "-until", "2026-12-07T17:03:27Z", logPath("orders-v1.log"))
	if r.Crashes != all.Crashes || r.Window.Skipped != 0 {
		t.Fatalf("wide window: kept %d of %d", r.Crashes, all.Crashes)
	}
	if g := findGroup(all, kindPanic, "index out of range"); g != nil {
		r, _ = report(t, "", "-since", g.FirstSeen, "-until", g.FirstSeen, logPath("orders-v1.log"))
		if findGroup(r, kindPanic, "index out of range") == nil {
			t.Errorf("a crash at exactly -since and -until should be kept: %s", g.FirstSeen)
		}
	}

	// The base log is from before the change, so the window leaves it alone.
	r, _ = report(t, "", "-since", "2026-12-07T17:03:27Z", "-base", logPath("orders-v1.log"), logPath("orders-v2.log"))
	if len(r.NotSeen) == 0 && r.New == 0 && len(r.Groups) == 0 {
		t.Errorf("base log should still be compared: %+v", r)
	}
}

func TestTimeWindowKeepsUntimedCrashes(t *testing.T) {
	r, code := report(t, readLog(t, "kinds/nil.log"), "-text", "-since", "2030-01-01T00:00:00Z")
	if code != exitOK || r.Crashes == 0 || r.Window.Untimed != r.Crashes || r.Window.Skipped != 0 {
		t.Fatalf("code %d crashes %d window %+v", code, r.Crashes, r.Window)
	}
	out, _ := runTool(t, readLog(t, "kinds/nil.log"), "-text", "-since", "2030-01-01T00:00:00Z")
	if !strings.Contains(out, "with no timestamp kept") {
		t.Errorf("summary should say untimed crashes were kept:\n%s", out)
	}
}

func TestTimeWindowUsage(t *testing.T) {
	for _, args := range [][]string{
		{"-since", "yesterday"},
		{"-until", "2026-12-07 17:00"},
		{"-since", "2026-12-07T18:00:00Z", "-until", "2026-12-07T17:00:00Z"},
	} {
		if out, code := runTool(t, "", append(args, logPath("healthy.log"))...); code != exitUsage {
			t.Errorf("%v: code %d: %s", args, code, out)
		}
	}
	if r, _ := report(t, "", logPath("healthy.log")); r.Window != nil {
		t.Errorf("no window flags, but window %+v", r.Window)
	}
}
