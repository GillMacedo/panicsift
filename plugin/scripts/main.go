// Command panicsift finds Go panics, fatal errors and crash exits in service
// and CI logs, and groups repeats by message and code location.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

const version = "0.1.0"

// Exit codes.
const (
	exitOK        = 0
	exitFound     = 1 // with -fail: crashes found, or new ones with -base
	exitUsage     = 2 // bad flags or a file that can't be opened
	exitUntrusted = 3 // an input can't be trusted, so there is no verdict
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(s string) error { *m = append(*m, s); return nil }

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("panicsift", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		base    multiFlag
		fail    = fs.Bool("fail", false, "exit 1 when crashes are found, or new ones with -base")
		asJSON  = fs.Bool("json", false, "print JSON")
		plain   = fs.Bool("text", false, "accept input that doesn't look like log output")
		showVer = fs.Bool("version", false, "print the version")
		since   = fs.String("since", "", "skip crashes before this RFC 3339 time")
		until   = fs.String("until", "", "skip crashes after this RFC 3339 time")
	)
	fs.Var(&base, "base", "a log from before the change, to compare with (repeatable)")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: panicsift [-fail] [-json] [-text] [-since TIME] [-until TIME] [-base FILE]... [FILE ...]\n\n"+
			"Reads Go program logs (plain, kubectl --prefix/--timestamps, docker compose,\n"+
			"CRI, Docker JSON, go test -json, journalctl -o json) and groups panics,\n"+
			"fatal errors and exits.\n"+
			"With no FILE, or with -, it reads stdin. Exit codes: 0 ok, 1 found with -fail,\n"+
			"2 usage or unreadable file, 3 input that can't be trusted.\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *showVer {
		fmt.Fprintln(stdout, "panicsift", version)
		return exitOK
	}
	win, err := parseWindow(*since, *until)
	if err != nil {
		fmt.Fprintln(stderr, "panicsift:", err)
		return exitUsage
	}
	files := fs.Args()
	if len(files) == 0 {
		files = []string{"-"}
	}
	stdinUsed := false
	read := func(names []string) ([]*Input, error) {
		var out []*Input
		for _, name := range names {
			var r io.Reader
			if name == "-" {
				if stdinUsed {
					return nil, fmt.Errorf("stdin can only be read once")
				}
				stdinUsed = true
				r = stdin
				name = "stdin"
			} else {
				f, err := os.Open(name)
				if err != nil {
					return nil, err
				}
				defer f.Close()
				if st, err := f.Stat(); err == nil && st.IsDir() {
					return nil, fmt.Errorf("%s is a directory", name)
				}
				r = f
			}
			in := readInput(name, r)
			if *plain {
				in.LogLines = in.Lines
			}
			checkLogLike(in)
			out = append(out, in)
		}
		return out, nil
	}
	heads, err := read(files)
	if err != nil {
		fmt.Fprintln(stderr, "panicsift:", err)
		return exitUsage
	}
	var bases []*Input
	if len(base) > 0 {
		bases, err = read(base)
		if err != nil {
			fmt.Fprintln(stderr, "panicsift:", err)
			return exitUsage
		}
	}

	r := buildReport(heads, bases, win)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		enc.Encode(r)
	} else {
		printReport(stdout, r)
	}
	switch {
	case !r.Trusted:
		return exitUntrusted
	case *fail && len(bases) > 0 && r.New > 0:
		return exitFound
	case *fail && len(bases) == 0 && r.Crashes > 0:
		return exitFound
	}
	return exitOK
}

// checkLogLike flags input that has no crash and doesn't look like a log,
// so that a text file of something else never comes back clean.
func checkLogLike(in *Input) {
	if len(in.Problems) > 0 || len(in.Crashes) > 0 {
		return
	}
	if in.LogLines*5 < in.Lines {
		in.Problems = append(in.Problems, fmt.Sprintf("only %d of %d lines look like log output (no timestamps, levels or known log formats), so this may not be a log; pass -text if it is plain program output", in.LogLines, in.Lines))
	}
}

// Window limits the crashes counted to a time range. Crashes with no
// timestamp can't be placed, so they are kept and counted as untimed.
type Window struct {
	Since   time.Time `json:"-"`
	Until   time.Time `json:"-"`
	From    string    `json:"since,omitempty"`
	To      string    `json:"until,omitempty"`
	Skipped int       `json:"skipped"`
	Untimed int       `json:"untimed"`
}

func parseWindow(since, until string) (*Window, error) {
	if since == "" && until == "" {
		return nil, nil
	}
	w := &Window{}
	for _, f := range []struct {
		name, value string
		t           *time.Time
	}{{"-since", since, &w.Since}, {"-until", until, &w.Until}} {
		if f.value == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, f.value)
		if err != nil {
			return nil, fmt.Errorf("%s %q is not an RFC 3339 time such as 2026-12-07T17:00:00Z", f.name, f.value)
		}
		*f.t = t
	}
	if !w.Since.IsZero() && !w.Until.IsZero() && w.Until.Before(w.Since) {
		return nil, fmt.Errorf("-until %s is before -since %s", until, since)
	}
	w.From, w.To = rfc(w.Since), rfc(w.Until)
	return w, nil
}

// apply drops the crashes outside the window from the inputs. Both ends are
// included.
func (w *Window) apply(ins []*Input) {
	for _, in := range ins {
		kept := in.Crashes[:0]
		for _, c := range in.Crashes {
			switch {
			case c.When.IsZero():
				w.Untimed++
			case !w.Since.IsZero() && c.When.Before(w.Since), !w.Until.IsZero() && c.When.After(w.Until):
				w.Skipped++
				continue
			}
			kept = append(kept, c)
		}
		in.Crashes = kept
	}
}

func (w *Window) String() string {
	from, to := "the start", "the end"
	if !w.Since.IsZero() {
		from = fmtTime(w.Since)
	}
	if !w.Until.IsZero() {
		to = fmtTime(w.Until)
	}
	s := fmt.Sprintf("Window: %s to %s (UTC); %s outside it skipped", from, to, plural(w.Skipped, "crash"))
	if w.Untimed > 0 {
		s += fmt.Sprintf(", %s with no timestamp kept", plural(w.Untimed, "crash"))
	}
	return s + "."
}

// Report is the whole result, also printed as JSON.
type Report struct {
	Version  string        `json:"version"`
	Trusted  bool          `json:"trusted"`
	Window   *Window       `json:"window,omitempty"`
	Inputs   []InputReport `json:"inputs"`
	Base     []InputReport `json:"base,omitempty"`
	Crashes  int           `json:"crashes"`
	Groups   []*Group      `json:"groups"`
	New      int           `json:"new,omitempty"`
	NotSeen  []*Group      `json:"not_seen,omitempty"`
	compared bool
}

type InputReport struct {
	Name     string    `json:"name"`
	Lines    int       `json:"lines"`
	Sources  int       `json:"sources"`
	First    time.Time `json:"-"`
	Last     time.Time `json:"-"`
	From     string    `json:"first,omitempty"`
	To       string    `json:"last,omitempty"`
	Crashes  int       `json:"crashes"`
	Problems []string  `json:"problems,omitempty"`
}

func inputReports(ins []*Input) ([]InputReport, bool) {
	ok := true
	var out []InputReport
	for _, in := range ins {
		if len(in.Problems) > 0 {
			ok = false
		}
		out = append(out, InputReport{Name: in.Name, Lines: in.Lines, Sources: len(in.Sources), First: in.First, Last: in.Last, From: rfc(in.First), To: rfc(in.Last), Crashes: len(in.Crashes), Problems: in.Problems})
	}
	return out, ok
}

func buildReport(heads, bases []*Input, win *Window) *Report {
	r := &Report{Version: version, Window: win}
	if win != nil {
		// Only the logs under test: a base log is from before the change,
		// so a window around the change would drop it.
		win.apply(heads)
	}
	var okHead, okBase bool
	r.Inputs, okHead = inputReports(heads)
	okBase = true
	if len(bases) > 0 {
		r.Base, okBase = inputReports(bases)
	}
	r.Trusted = okHead && okBase
	r.Groups = groupCrashes(heads)
	for _, g := range r.Groups {
		r.Crashes += g.Count
		g.FirstSeen, g.LastSeen = rfc(g.First), rfc(g.Last)
	}
	if len(bases) > 0 && r.Trusted {
		defer func() {
			for _, g := range r.NotSeen {
				g.FirstSeen, g.LastSeen = rfc(g.First), rfc(g.Last)
			}
		}()
		r.compared = true
		r.NotSeen = compareGroups(groupCrashes(bases), r.Groups)
		for _, g := range r.Groups {
			if g.Status == "new" {
				r.New++
			}
		}
	}
	return r
}

var kindText = map[string]string{
	kindPanic:     "panic: the process exited",
	kindFatal:     "fatal error: the process exited, and recover can't catch this",
	kindSignal:    "fatal signal: the process exited",
	kindTimeout:   "test timeout: the test binary exited",
	kindHTTP:      "panic recovered by net/http: that request failed, the process kept running",
	kindRecovered: "recovered panic logged with a stack: the process kept running",
	kindStack:     "stack trace in the log with no panic line",
	kindExit:      "non-zero exit with no panic",
	kindFatalLog:  "fatal-level log line: the program exits after logging it",
	kindTestFail:  "tests failed, with no panic",
}

func printReport(w io.Writer, r *Report) {
	if !r.Trusted {
		fmt.Fprintln(w, "panicsift can't give a result: an input can't be trusted.")
		if r.Window != nil {
			fmt.Fprintln(w, "  "+r.Window.String())
		}
		for _, set := range [][]InputReport{r.Base, r.Inputs} {
			for _, in := range set {
				for _, p := range in.Problems {
					fmt.Fprintf(w, "  %s: %s\n", in.Name, p)
				}
			}
		}
		if len(r.Groups) > 0 {
			fmt.Fprintln(w, "\nWhat could be read, which may be incomplete:")
			fmt.Fprintln(w)
			printGroups(w, r.Groups, r)
		} else {
			fmt.Fprintln(w, "\nNo crash could be read, but that doesn't mean there wasn't one. Fix the input and run again.")
		}
		return
	}
	fmt.Fprintln(w, summaryLine(r))
	if r.Window != nil {
		fmt.Fprintln(w, r.Window)
	}
	if len(r.Groups) == 0 && len(r.NotSeen) == 0 {
		return
	}
	fmt.Fprintln(w)
	if r.compared {
		var news, still []*Group
		for _, g := range r.Groups {
			if g.Status == "new" {
				news = append(news, g)
			} else {
				still = append(still, g)
			}
		}
		section := func(title string, gs []*Group) {
			if len(gs) == 0 {
				return
			}
			fmt.Fprintln(w, title)
			fmt.Fprintln(w)
			printGroups(w, gs, r)
		}
		section("NEW since the base log:", news)
		section("STILL THERE:", still)
		if len(r.NotSeen) > 0 {
			fmt.Fprintln(w, "NOT SEEN in these logs, which doesn't prove a fix if the logs cover less time or traffic:")
			for _, g := range r.NotSeen {
				fmt.Fprintf(w, "  %dx in base  %s: %s%s\n", g.Count, g.Kind, clip(g.Message, 100), atSuffix(g))
			}
		}
		return
	}
	printGroups(w, r.Groups, r)
}

func atSuffix(g *Group) string {
	if g.At == nil {
		return ""
	}
	return "  at " + g.At.Func
}

func summaryLine(r *Report) string {
	lines, sources := 0, 0
	var first, last time.Time
	for _, in := range r.Inputs {
		lines += in.Lines
		sources += in.Sources
		if !in.First.IsZero() && (first.IsZero() || in.First.Before(first)) {
			first = in.First
		}
		if in.Last.After(last) {
			last = in.Last
		}
	}
	read := fmt.Sprintf("%s %s", plural(lines, "line"), "read")
	if len(r.Inputs) > 1 {
		read += fmt.Sprintf(" from %d inputs", len(r.Inputs))
	}
	if sources > 1 {
		read += fmt.Sprintf(", %d sources", sources)
	}
	if !first.IsZero() {
		read += fmt.Sprintf(", %s to %s", fmtTime(first), fmtTime(last))
	}
	if len(r.Groups) == 0 {
		found := "found"
		if r.Window != nil {
			found = "found in the time window"
		}
		s := "No Go panics, fatal errors or crash exits " + found + ". " + upper(read) + "."
		if r.compared && len(r.NotSeen) > 0 {
			s += fmt.Sprintf(" %d from the base log not seen.", len(r.NotSeen))
		}
		return s
	}
	s := fmt.Sprintf("%s in %s (%s).", plural(r.Crashes, "crash"), plural(len(r.Groups), "group"), read)
	if r.compared {
		s += fmt.Sprintf(" New since base: %d. Still there: %d. Not seen: %d.", r.New, len(r.Groups)-r.New, len(r.NotSeen))
	}
	return s
}

func printGroups(w io.Writer, gs []*Group, r *Report) {
	for i, g := range gs {
		count := fmt.Sprintf("%dx", g.Count)
		if g.Status == "still there" {
			count = fmt.Sprintf("%dx (base %dx)", g.Count, g.BaseCount)
		}
		fmt.Fprintf(w, "%d. %s  %s\n", i+1, count, kindText[g.Kind])
		fmt.Fprintf(w, "   %s\n", clip(g.Message, 200))
		if len(g.Tests) > 0 {
			fmt.Fprintf(w, "   running tests: %s\n", strings.Join(g.Tests, ", "))
		}
		if g.At != nil {
			fmt.Fprintf(w, "   at   %s%s\n", g.At.Func, fileSuffix(*g.At))
			for _, v := range g.Via {
				fmt.Fprintf(w, "   via  %s%s\n", v.Func, fileSuffix(v))
			}
		}
		if len(g.Sources) > 0 {
			fmt.Fprintf(w, "   in   %s\n", sourcesText(g.Sources))
		}
		if !g.First.IsZero() {
			if g.First.Equal(g.Last) {
				fmt.Fprintf(w, "   when %s\n", fmtTime(g.First))
			} else {
				fmt.Fprintf(w, "   when %s to %s\n", fmtTime(g.First), fmtTime(g.Last))
			}
		}
		fmt.Fprintf(w, "   first at %s\n", g.Example)
		if g.CutOff > 0 {
			fmt.Fprintf(w, "   %d cut off\n", g.CutOff)
		}
		fmt.Fprintln(w)
	}
}

func fileSuffix(f Frame) string {
	if f.File == "" {
		return ""
	}
	return fmt.Sprintf(" (%s:%d)", f.File, f.Line)
}

func sourcesText(m map[string]int) string {
	type kv struct {
		k string
		v int
	}
	var kvs []kv
	for k, v := range m {
		kvs = append(kvs, kv{k, v})
	}
	sortKV(kvs, func(a, b kv) bool {
		if a.v != b.v {
			return a.v > b.v
		}
		return a.k < b.k
	})
	var parts []string
	for i, e := range kvs {
		if i == 4 {
			parts = append(parts, fmt.Sprintf("and %d more", len(kvs)-4))
			break
		}
		parts = append(parts, fmt.Sprintf("%s (%d)", e.k, e.v))
	}
	return strings.Join(parts, ", ")
}

func sortKV[T any](s []T, less func(a, b T) bool) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && less(s[j], s[j-1]); j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// rfc formats a time for JSON, or returns "" for no time.
func rfc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func fmtTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05")
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	if strings.HasSuffix(word, "sh") {
		return strconv.Itoa(n) + " " + word + "es"
	}
	return strconv.Itoa(n) + " " + word + "s"
}

func upper(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func itoa(n int) string { return strconv.Itoa(n) }
