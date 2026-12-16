// promptcheck runs a file of test cases against any command that wraps a
// prompt or model, and fails when the output stops meeting expectations.
// It is a regression test for prompts. Standard library only.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	version = "0.1.0"
	usage   = `usage: promptcheck --cmd "COMMAND" [--timeout 60s] [--jobs 1] [--json] <cases.jsonl>

Each line of the cases file is one JSON object:
  {"name": "refund", "input": "I want my money back", "expect": {"contains": ["refund"]}}
COMMAND gets the input on standard input and must print the model's answer.`
)

// Expect lists what a case's output must satisfy. Every field that is set is checked.
type Expect struct {
	Equals      *string        `json:"equals"`
	Contains    []string       `json:"contains"`
	NotContains []string       `json:"not_contains"`
	Regex       string         `json:"regex"`
	MaxChars    int            `json:"max_chars"`
	JSON        bool           `json:"json"`
	JSONFields  map[string]any `json:"json_fields"`
}

// Case is one line of the cases file.
type Case struct {
	Name   string `json:"name"`
	Input  string `json:"input"`
	Expect Expect `json:"expect"`
}

// Result is what happened when one case ran.
type Result struct {
	Name     string   `json:"name"`
	Passed   bool     `json:"passed"`
	Failures []string `json:"failures"`
	Output   string   `json:"output"`
	Seconds  float64  `json:"seconds"`
}

// ReadCases parses a JSON Lines cases file. Blank lines and lines starting with # are skipped.
func ReadCases(r io.Reader) ([]Case, error) {
	var cases []Case
	seen := map[string]int{}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for n := 1; scanner.Scan(); n++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var c Case
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&c); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		if c.Name == "" {
			return nil, fmt.Errorf("line %d: the case has no name", n)
		}
		if first, dup := seen[c.Name]; dup {
			return nil, fmt.Errorf("line %d: the name %q is already used on line %d", n, c.Name, first)
		}
		seen[c.Name] = n
		if c.Expect.Regex != "" {
			if _, err := regexp.Compile(c.Expect.Regex); err != nil {
				return nil, fmt.Errorf("line %d: bad regex: %w", n, err)
			}
		}
		if reflect.DeepEqual(c.Expect, Expect{}) {
			return nil, fmt.Errorf("line %d: case %q expects nothing, so it can never fail", n, c.Name)
		}
		cases = append(cases, c)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(cases) == 0 {
		return nil, errors.New("the file has no cases")
	}
	return cases, nil
}

// lookup follows a dotted path such as "order.items.0.sku" into decoded JSON.
func lookup(value any, path string) (any, bool) {
	for _, key := range strings.Split(path, ".") {
		switch node := value.(type) {
		case map[string]any:
			next, ok := node[key]
			if !ok {
				return nil, false
			}
			value = next
		case []any:
			var index int
			if _, err := fmt.Sscanf(key, "%d", &index); err != nil || index < 0 || index >= len(node) || fmt.Sprint(index) != key {
				return nil, false
			}
			value = node[index]
		default:
			return nil, false
		}
	}
	return value, true
}

func show(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// Check compares one output with what the case expects and returns every way it falls short.
func Check(output string, e Expect) []string {
	var failures []string
	fail := func(format string, args ...any) { failures = append(failures, fmt.Sprintf(format, args...)) }
	text := strings.TrimSpace(output)
	lower := strings.ToLower(text)

	if e.Equals != nil && text != strings.TrimSpace(*e.Equals) {
		fail("equals: expected %q", *e.Equals)
	}
	for _, want := range e.Contains {
		if !strings.Contains(lower, strings.ToLower(want)) {
			fail("contains %q: not found", want)
		}
	}
	for _, banned := range e.NotContains {
		if strings.Contains(lower, strings.ToLower(banned)) {
			fail("not_contains %q: found", banned)
		}
	}
	if e.Regex != "" && !regexp.MustCompile(e.Regex).MatchString(text) {
		fail("regex %s: no match", e.Regex)
	}
	if e.MaxChars > 0 && len([]rune(text)) > e.MaxChars {
		fail("max_chars %d: the output is %d characters", e.MaxChars, len([]rune(text)))
	}
	if e.JSON || len(e.JSONFields) > 0 {
		var decoded any
		if err := json.Unmarshal([]byte(text), &decoded); err != nil {
			fail("json: the output is not valid JSON (%v)", err)
			return failures
		}
		paths := make([]string, 0, len(e.JSONFields))
		for path := range e.JSONFields {
			paths = append(paths, path)
		}
		sortStrings(paths)
		for _, path := range paths {
			got, ok := lookup(decoded, path)
			if !ok {
				fail("json_fields %s: missing", path)
			} else if !reflect.DeepEqual(got, e.JSONFields[path]) {
				fail("json_fields %s: expected %s, got %s", path, show(e.JSONFields[path]), show(got))
			}
		}
	}
	return failures
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// Run feeds one case to the command and checks what comes back.
func Run(c Case, command string, timeout time.Duration) Result {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Stdin = strings.NewReader(c.Input)
	cmd.Env = append(os.Environ(), "PROMPTCHECK_CASE="+c.Name)
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	started := time.Now()
	err := cmd.Run()
	result := Result{Name: c.Name, Output: stdout.String(), Seconds: time.Since(started).Seconds()}
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		result.Failures = []string{fmt.Sprintf("the command did not finish within %s", timeout)}
	case err != nil:
		detail := strings.TrimSpace(stderr.String())
		if len(detail) > 300 {
			detail = detail[:300] + "..."
		}
		result.Failures = []string{strings.TrimSpace(fmt.Sprintf("the command failed (%v) %s", err, detail))}
	default:
		result.Failures = Check(result.Output, c.Expect)
	}
	result.Passed = len(result.Failures) == 0
	return result
}

// RunAll runs every case, at most jobs at a time, and returns results in file order.
func RunAll(cases []Case, command string, timeout time.Duration, jobs int) []Result {
	results := make([]Result, len(cases))
	slots := make(chan struct{}, jobs)
	var wg sync.WaitGroup
	for i, c := range cases {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			results[i] = Run(c, command, timeout)
			<-slots
		}()
	}
	wg.Wait()
	return results
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("promptcheck", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	command := flags.String("cmd", "", "")
	timeout := flags.Duration("timeout", 60*time.Second, "")
	jobs := flags.Int("jobs", 1, "")
	asJSON := flags.Bool("json", false, "")
	showVersion := flags.Bool("version", false, "")
	if err := flags.Parse(args); err != nil {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stdout, "promptcheck", version)
		return 0
	}
	if flags.NArg() != 1 || strings.TrimSpace(*command) == "" || *jobs < 1 || *timeout <= 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	file, err := os.Open(flags.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, "promptcheck:", err)
		return 2
	}
	defer file.Close()
	cases, err := ReadCases(file)
	if err != nil {
		fmt.Fprintf(stderr, "promptcheck: %s: %v\n", flags.Arg(0), err)
		return 2
	}

	results := RunAll(cases, *command, *timeout, *jobs)
	failed := 0
	for _, r := range results {
		if !r.Passed {
			failed++
		}
	}
	if *asJSON {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		_ = encoder.Encode(map[string]any{"cases": len(results), "passed": len(results) - failed, "failed": failed, "results": results})
	} else {
		for _, r := range results {
			verdict := "PASS"
			if !r.Passed {
				verdict = "FAIL"
			}
			fmt.Fprintf(stdout, "%s  %s  (%.1fs)\n", verdict, r.Name, r.Seconds)
			for _, f := range r.Failures {
				fmt.Fprintf(stdout, "      %s\n", f)
			}
		}
		fmt.Fprintf(stdout, "%d cases, %d passed, %d failed\n", len(results), len(results)-failed, failed)
	}
	if failed > 0 {
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
