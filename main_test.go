package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func str(s string) *string { return &s }

func TestCheck(t *testing.T) {
	cases := []struct {
		name   string
		output string
		expect Expect
		want   string // a fragment of the failure, or "" when the output should pass
	}{
		{"equals trims", "  yes\n", Expect{Equals: str("yes")}, ""},
		{"equals differs", "no", Expect{Equals: str("yes")}, `equals: expected "yes"`},
		{"equals empty", "something", Expect{Equals: str("")}, "equals"},
		{"contains ignores case", "We will REFUND you", Expect{Contains: []string{"refund", "we will"}}, ""},
		{"contains missing", "We will help", Expect{Contains: []string{"refund"}}, `contains "refund": not found`},
		{"not_contains found", "Sorry about that", Expect{NotContains: []string{"sorry"}}, `not_contains "sorry": found`},
		{"not_contains clean", "Done", Expect{NotContains: []string{"sorry"}}, ""},
		{"regex match", "Order #4417 shipped", Expect{Regex: `#\d{4}`}, ""},
		{"regex miss", "Order shipped", Expect{Regex: `#\d{4}`}, "regex"},
		{"max_chars counts characters", "h" + string(rune(233)) + "llo", Expect{MaxChars: 5}, ""},
		{"max_chars over", "hello!", Expect{MaxChars: 5}, "max_chars 5: the output is 6 characters"},
		{"json valid", `{"a": 1}`, Expect{JSON: true}, ""},
		{"json invalid", "Sure! {\"a\": 1}", Expect{JSON: true}, "json: the output is not valid JSON"},
		{"json field", `{"category": "billing", "order": {"items": [{"sku": "T1"}]}, "urgent": true, "n": 2}`,
			Expect{JSONFields: map[string]any{"category": "billing", "order.items.0.sku": "T1", "urgent": true, "n": float64(2)}}, ""},
		{"json field wrong", `{"category": "shipping"}`, Expect{JSONFields: map[string]any{"category": "billing"}}, `json_fields category: expected "billing", got "shipping"`},
		{"json field missing", `{"a": [1]}`, Expect{JSONFields: map[string]any{"a.3": 1.0}}, "json_fields a.3: missing"},
	}
	for _, c := range cases {
		got := strings.Join(Check(c.output, c.expect), "; ")
		if c.want == "" && got != "" {
			t.Errorf("%s: expected a pass, got %s", c.name, got)
		}
		if c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: want %q in %q", c.name, c.want, got)
		}
	}
	if got := Check("Sorry, no", Expect{Contains: []string{"refund"}, NotContains: []string{"sorry"}, MaxChars: 3}); len(got) != 3 {
		t.Errorf("every failed check should be reported, got %v", got)
	}
}

func TestReadCases(t *testing.T) {
	good := "# support bot\n\n" + `{"name": "a", "input": "hi", "expect": {"contains": ["hello"]}}` + "\n" + `{"name": "b", "expect": {"json": true}}` + "\n"
	cases, err := ReadCases(strings.NewReader(good))
	if err != nil || len(cases) != 2 || cases[0].Input != "hi" || cases[1].Name != "b" {
		t.Fatalf("got %+v, %v", cases, err)
	}
	one := `{"name": "a", "expect": {"json": true}}`
	bad := [][2]string{
		{"", "no cases"},
		{`{"name": "a", "expect": {"json": true}` + "\n", "line 1"},
		{`{"input": "x", "expect": {"json": true}}`, "no name"},
		{`{"name": "a", "expect": {}}`, "expects nothing"},
		{`{"name": "a", "expect": {"regex": "("}}`, "bad regex"},
		{`{"name": "a", "expect": {"contain": ["x"]}}`, "unknown field"},
		{one + "\n" + one, "already used on line 1"},
	}
	for _, c := range bad {
		if _, err := ReadCases(strings.NewReader(c[0])); err == nil || !strings.Contains(err.Error(), c[1]) {
			t.Errorf("%q: want error containing %q, got %v", c[0], c[1], err)
		}
	}
}

func TestRunFeedsInputAndReportsCommandProblems(t *testing.T) {
	echo := Run(Case{Name: "echo", Input: "refund please", Expect: Expect{Contains: []string{"REFUND"}}}, "tr a-z A-Z", time.Minute)
	if !echo.Passed || strings.TrimSpace(echo.Output) != "REFUND PLEASE" {
		t.Fatalf("got %+v", echo)
	}
	named := Run(Case{Name: "my-case", Expect: Expect{Equals: str("my-case")}}, `echo "$PROMPTCHECK_CASE"`, time.Minute)
	if !named.Passed {
		t.Fatalf("the case name should be in the environment, got %+v", named)
	}
	broken := Run(Case{Name: "x", Expect: Expect{JSON: true}}, "echo oops >&2; exit 3", time.Minute)
	if broken.Passed || !strings.Contains(broken.Failures[0], "the command failed") || !strings.Contains(broken.Failures[0], "oops") {
		t.Fatalf("got %+v", broken)
	}
	slow := Run(Case{Name: "x", Expect: Expect{JSON: true}}, "sleep 5", 200*time.Millisecond)
	if slow.Passed || !strings.Contains(slow.Failures[0], "did not finish within 200ms") || slow.Seconds > 3 {
		t.Fatalf("got %+v", slow)
	}
}

func TestCommandLine(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "cases.jsonl")
	lines := `{"name": "upper", "input": "hello", "expect": {"equals": "HELLO"}}` + "\n" + `{"name": "polite", "input": "sorry", "expect": {"not_contains": ["sorry"]}}` + "\n" + `{"name": "short", "input": "abc", "expect": {"max_chars": 3}}` + "\n"
	if err := os.WriteFile(file, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"--cmd", "tr a-z A-Z", "--jobs", "3", file}, &stdout, &stderr); code != 1 {
		t.Fatalf("one case fails, so the exit code should be 1, got %d: %s", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"PASS  upper", "FAIL  polite", `not_contains "sorry": found`, "PASS  short", "3 cases, 2 passed, 1 failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("want %q in:\n%s", want, out)
		}
	}
	if strings.Index(out, "upper") > strings.Index(out, "polite") || strings.Index(out, "polite") > strings.Index(out, "short") {
		t.Errorf("results should stay in file order:\n%s", out)
	}

	stdout.Reset()
	if code := run([]string{"--cmd", "cat", "--json", file}, &stdout, &stderr); code != 1 {
		t.Fatalf("got exit %d", code)
	}
	var report struct {
		Cases, Passed, Failed int
		Results               []Result
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil || report.Cases != 3 || report.Failed != 2 || report.Results[2].Name != "short" || !report.Results[2].Passed {
		t.Fatalf("bad JSON report (%v): %s", err, stdout.String())
	}

	only := filepath.Join(dir, "ok.jsonl")
	if err := os.WriteFile(only, []byte(`{"name": "ok", "input": "x", "expect": {"equals": "x"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"--cmd", "cat", only}, &stdout, &stderr); code != 0 {
		t.Fatalf("all cases pass, so the exit code should be 0, got %d", code)
	}
	for _, args := range [][]string{{}, {file}, {"--cmd", "cat"}, {"--cmd", "cat", "--jobs", "0", file}, {"--cmd", "cat", filepath.Join(dir, "missing.jsonl")}, {"--nope"}} {
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("%v should exit 2, got %d", args, code)
		}
	}
}
