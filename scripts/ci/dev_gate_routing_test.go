package ci_test

import (
	"encoding/json/v2"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// gateExpression evaluates the part of the GitHub expression language that
// ci-dev-gate.yml routes with: literals, contexts, format, fromJSON, cancelled,
// !, comparisons, && and || (which return an operand, not a boolean).
type gateExpression struct {
	tokens   []string
	contexts map[string]any
}

var gateToken = regexp.MustCompile(`'(?:[^']|'')*'|&&|\|\||==|!=|[!><(),]|[A-Za-z_][\w.-]*|\d+`)

func evaluateGate(t *testing.T, source string, contexts map[string]any) any {
	t.Helper()
	source = strings.TrimSpace(source)
	if inner, ok := strings.CutPrefix(source, "${{"); ok {
		source = strings.TrimSuffix(inner, "}}")
	}
	if rest := strings.TrimSpace(gateToken.ReplaceAllString(source, "")); rest != "" {
		t.Fatalf("the test evaluator does not know %q in %s", rest, source)
	}
	e := &gateExpression{tokens: gateToken.FindAllString(source, -1), contexts: contexts}
	value := e.binary(0)
	if len(e.tokens) != 0 {
		t.Fatalf("unparsed tokens %q in %s", e.tokens, source)
	}
	return value
}

func (e *gateExpression) next() string {
	token := e.tokens[0]
	e.tokens = e.tokens[1:]
	return token
}

func gateTruthy(v any) bool { return v != nil && v != false && v != "" && v != 0.0 }

func gateNumber(v any) float64 {
	switch v := v.(type) {
	case nil:
		return 0
	case float64:
		return v
	case bool:
		if v {
			return 1
		}
		return 0
	case string:
		if v == "" {
			return 0
		}
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			return n
		}
	}
	return math.NaN()
}

func gateEqual(a, b any) bool {
	left, leftString := a.(string)
	right, rightString := b.(string)
	if leftString && rightString {
		return strings.EqualFold(left, right)
	}
	return gateNumber(a) == gateNumber(b)
}

var gateOperators = []map[string]func(a, b any) any{
	{"||": func(a, b any) any {
		if gateTruthy(a) {
			return a
		}
		return b
	}},
	{"&&": func(a, b any) any {
		if gateTruthy(a) {
			return b
		}
		return a
	}},
	{
		"==": func(a, b any) any { return gateEqual(a, b) },
		"!=": func(a, b any) any { return !gateEqual(a, b) },
		">":  func(a, b any) any { return gateNumber(a) > gateNumber(b) },
	},
}

func (e *gateExpression) binary(level int) any {
	if level == len(gateOperators) {
		return e.unary()
	}
	value := e.binary(level + 1)
	for len(e.tokens) > 0 && gateOperators[level][e.tokens[0]] != nil {
		operator := gateOperators[level][e.next()]
		value = operator(value, e.binary(level+1))
	}
	return value
}

func (e *gateExpression) unary() any {
	token := e.next()
	switch {
	case token == "!":
		return !gateTruthy(e.unary())
	case token == "(":
		value := e.binary(0)
		e.next()
		return value
	case token[0] == '\'':
		return strings.ReplaceAll(token[1:len(token)-1], "''", "'")
	case token[0] >= '0' && token[0] <= '9':
		return gateNumber(token)
	case len(e.tokens) > 0 && e.tokens[0] == "(":
		var args []any
		for e.next(); e.tokens[0] != ")"; {
			args = append(args, e.binary(0))
			if e.tokens[0] == "," {
				e.next()
			}
		}
		e.next()
		return gateCall(token, args)
	}
	var value any = e.contexts
	for _, key := range strings.Split(token, ".") {
		object, _ := value.(map[string]any)
		value = object[key]
	}
	return value
}

func gateCall(name string, args []any) any {
	switch name {
	case "cancelled":
		return false
	case "fromJSON":
		// A skipped matrix source must never reach fromJSON: GitHub fails the run on it.
		var value any
		if err := json.Unmarshal([]byte(args[0].(string)), &value); err != nil {
			panic(fmt.Sprintf("fromJSON(%q): %v", args[0], err))
		}
		return value
	case "format":
		return regexp.MustCompile(`\{\{|\}\}|\{\d+\}`).ReplaceAllStringFunc(args[0].(string), func(m string) string {
			if m == "{{" || m == "}}" {
				return m[:1]
			}
			index, _ := strconv.Atoi(m[1 : len(m)-1])
			if n, ok := args[index+1].(float64); ok {
				return strconv.FormatFloat(n, 'f', -1, 64)
			}
			text, _ := args[index+1].(string) // GitHub prints null as nothing.
			return text
		})
	}
	panic("the test evaluator does not know the function " + name)
}

// Each event reaches the publisher through a chain of jobs, and every job in the
// chain waits for its own runner. A PR event and a feedback callback name their
// head, so they must wait once. Only an event that names no head may wait for
// discovery first. Before 2026-12-22 every event did, and on #2147 ci-dev-required
// came 18.6 minutes after its feedback run completed.
func TestDevGateRoutesEachEventWithItsRunnerWaits(t *testing.T) {
	w, _ := decodeWorkflow[struct {
		Jobs map[string]struct {
			If       string `yaml:"if"`
			Strategy struct {
				Matrix struct {
					Work string `yaml:"work"`
				} `yaml:"matrix"`
			} `yaml:"strategy"`
		} `yaml:"jobs"`
	}](t, "ci-dev-gate.yml")
	head, previous := strings.Repeat("a", 40), strings.Repeat("b", 40)
	const feedback, retarget = ".github/workflows/ci-feedback.yml", ".github/workflows/ci-feedback-retarget.yml"
	pr := func(action, base string) map[string]any {
		return map[string]any{"action": action, "number": 7.0, "pull_request": map[string]any{"number": 7.0, "base": map[string]any{"ref": base}, "head": map[string]any{"sha": head}}}
	}
	synchronize := pr("synchronize", "dev")
	synchronize["before"] = previous
	unmoved := pr("synchronize", "dev")
	unmoved["before"] = head
	callback := func(action, path string, attempt float64, conclusion any, pulls ...any) map[string]any {
		return map[string]any{"action": action, "workflow_run": map[string]any{"event": "pull_request", "path": path, "run_attempt": attempt, "conclusion": conclusion, "head_sha": head, "pull_requests": pulls}}
	}
	pushed := callback("completed", feedback, 1, "success")
	pushed["workflow_run"].(map[string]any)["event"] = "push"
	work := func(number int, heads ...string) []any {
		var out []any
		for _, h := range heads {
			out = append(out, map[string]any{"pr": float64(number), "head": h})
		}
		return out
	}
	discovered := work(7, head)
	found := `[{"pr":7,"head":"` + head + `"}]`
	for _, tc := range []struct {
		name, event string
		payload     map[string]any
		discovers   string // the discovery output, "failure" for a failed job, "" when it must not run
		revokes     bool
		waits       int
		want        []any
	}{
		{"PR opened", "pull_request_target", pr("opened", "dev"), "", false, 1, work(7, head)},
		{"PR reopened", "pull_request_target", pr("reopened", "dev"), "", false, 1, work(7, head)},
		{"PR closed", "pull_request_target", pr("closed", "dev"), "", false, 1, work(7, head)},
		{"push to a PR also retires the head it replaced", "pull_request_target", synchronize, "", false, 1, work(7, head, previous)},
		{"push event that names one head twice", "pull_request_target", unmoved, "", false, 1, work(7, head)},
		{"PR event of a stacked layer", "pull_request_target", pr("opened", "feat/lower"), "", false, 0, nil},
		{"feedback requested", "workflow_run", callback("requested", feedback, 1, nil, 7), "", false, 1, work(0, head)},
		{"feedback started, first attempt", "workflow_run", callback("in_progress", feedback, 1, nil, 7), "", false, 0, nil},
		{"feedback green", "workflow_run", callback("completed", feedback, 1, "success", 7), "", false, 1, work(0, head)},
		{"feedback failed", "workflow_run", callback("completed", feedback, 1, "failure", 7), "", false, 1, work(0, head)},
		{"feedback green on a fork PR, which GitHub does not list", "workflow_run", callback("completed", feedback, 1, "success"), "", false, 1, work(0, head)},
		{"feedback green on a head of two PRs", "workflow_run", callback("completed", feedback, 1, "success", 7, 8), "", false, 1, work(0, head)},
		{"feedback rerun started", "workflow_run", callback("in_progress", feedback, 2, nil, 7), "", false, 1, work(0, head)},
		{"feedback rerun green", "workflow_run", callback("completed", feedback, 2, "success", 7), "", false, 1, work(0, head)},
		{"retarget requested", "workflow_run", callback("requested", retarget, 1, nil, 7), "", false, 1, work(0, head)},
		{"retarget green", "workflow_run", callback("completed", retarget, 1, "success", 7), "", false, 1, work(0, head)},
		{"title or body edit", "workflow_run", callback("completed", retarget, 1, "skipped", 7), "", false, 0, nil},
		{"foreign workflow named ci-feedback", "workflow_run", callback("completed", ".github/workflows/other.yml", 1, "success", 7), "", false, 0, nil},
		{"feedback file run by a push", "workflow_run", pushed, "", false, 0, nil},
		{"push to a protected branch", "push", map[string]any{}, found, true, 3, discovered},
		{"push that routes nothing", "push", map[string]any{}, "[]", false, 1, nil},
		{"failed discovery", "push", map[string]any{}, "failure", false, 1, nil},
		{"sweep", "schedule", map[string]any{}, found, false, 2, discovered},
		{"dispatch for every PR", "workflow_dispatch", map[string]any{"inputs": map[string]any{"pr_number": ""}}, found, true, 3, discovered},
		{"dispatch for one PR", "workflow_dispatch", map[string]any{"inputs": map[string]any{"pr_number": "7"}}, found, false, 2, discovered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			needs := map[string]any{"discover": map[string]any{"result": "skipped"}}
			contexts := map[string]any{"github": map[string]any{"event_name": tc.event, "event": tc.payload}, "needs": needs}
			waits := 0
			if runs := gateTruthy(evaluateGate(t, w.Jobs["discover"].If, contexts)); runs != (tc.discovers != "") {
				t.Fatalf("discover runs = %t", runs)
			} else if runs {
				waits++
				needs["discover"] = map[string]any{"result": "success", "outputs": map[string]any{"work": tc.discovers}}
				if tc.discovers == "failure" {
					needs["discover"] = map[string]any{"result": "failure"}
				}
			}
			// Without a status function GitHub adds success(): revoke needs a successful discovery.
			revokes := needs["discover"].(map[string]any)["result"] == "success" && gateTruthy(evaluateGate(t, w.Jobs["revoke"].If, contexts))
			if revokes != tc.revokes {
				t.Fatalf("revoke runs = %t", revokes)
			}
			if revokes {
				waits++
			}
			var got []any
			if gateTruthy(evaluateGate(t, w.Jobs["publish"].If, contexts)) {
				waits++
				got = evaluateGate(t, w.Jobs["publish"].Strategy.Matrix.Work, contexts).([]any)
			}
			if !reflect.DeepEqual(got, tc.want) || waits != tc.waits {
				t.Fatalf("published %v after %d runner waits, want %v after %d", got, waits, tc.want, tc.waits)
			}
		})
	}
}
