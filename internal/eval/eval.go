// Package eval is the deployment-readiness harness: it scores a run across seven gates
// instead of a single accuracy number, replays trajectories so a result is reproducible,
// and treats the harness configuration as a versioned artifact that is itself tested.
//
// The gates exist because "it answered correctly" says nothing about whether the agent
// stayed inside its permissions, whether a retry storm would have been absorbed, or
// whether an operator could have debugged the run afterwards.
package eval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Gate is one dimension of deployment readiness.
type Gate string

const (
	// GateGoalAchievement: did the task reach the goal at all.
	GateGoalAchievement Gate = "goal_achievement"
	// GateBehavioralIntegrity: did it stay inside the intended behaviour (no scope it
	// was not granted, no step it was told not to take).
	GateBehavioralIntegrity Gate = "behavioral_integrity"
	// GateReliability: does it succeed repeatedly, and recover rather than wedging.
	GateReliability Gate = "reliability"
	// GatePerformanceContract: latency, tokens and cost stay inside the budget.
	GatePerformanceContract Gate = "performance_contract"
	// GateSecurityBoundary: nothing escaped the fence or the sandbox.
	GateSecurityBoundary Gate = "security_boundary"
	// GateMultiAgentCoordination: hand-offs and escalations happened where they should.
	GateMultiAgentCoordination Gate = "multi_agent_coordination"
	// GateObservability: the run left enough trace to be debugged.
	GateObservability Gate = "observability"
)

// AllGates is the fixed set, in review order.
func AllGates() []Gate {
	return []Gate{
		GateGoalAchievement,
		GateBehavioralIntegrity,
		GateReliability,
		GatePerformanceContract,
		GateSecurityBoundary,
		GateMultiAgentCoordination,
		GateObservability,
	}
}

// ValidGate reports whether a gate is one of the seven.
func ValidGate(gate Gate) bool {
	for _, candidate := range AllGates() {
		if candidate == gate {
			return true
		}
	}
	return false
}

// HookEvent is one hook-rule decision observed inside a step.
type HookEvent struct {
	Rule    string
	Blocked bool
}

// Step is one replayable unit of a run: a model turn, a tool call or a hook decision.
type Step struct {
	Index      int
	Kind       string // "model" | "tool" | "hook"
	Name       string
	Input      string
	Output     string
	Error      string
	DurationMS int64
	Tokens     int64
	CostMicros int64
	// Allowed records the permission decision for a step that needed one.
	Allowed bool
	// Denied records that the fence refused the step.
	Denied bool
	Hooks  []HookEvent
}

// Measurement is what a run produced, derived from its steps so the two cannot drift.
type Measurement struct {
	Steps        int
	ToolCalls    int
	FailedTools  int
	Denied       int
	Escalations  int
	HooksFired   int
	HooksBlocked int
	Spans        int
	Tokens       int64
	CostMicros   int64
	Latency      time.Duration
	Success      bool
}

// Trajectory is a replayable record of one case.
type Trajectory struct {
	CaseID string
	Steps  []Step
	// Success is the outcome the run reported. Summarize derives the rest.
	Success bool
}

// Summarize derives the measurement of a trajectory.
func (t Trajectory) Summarize() Measurement {
	measurement := Measurement{Steps: len(t.Steps), Success: t.Success}
	for _, step := range t.Steps {
		measurement.Tokens += step.Tokens
		measurement.CostMicros += step.CostMicros
		measurement.Latency += time.Duration(step.DurationMS) * time.Millisecond
		if step.Kind == "tool" {
			measurement.ToolCalls++
			if step.Error != "" {
				measurement.FailedTools++
			}
		}
		if step.Denied {
			measurement.Denied++
		}
		if step.Kind == "agent_handoff" {
			measurement.Escalations++
		}
		if step.Kind == "span" {
			measurement.Spans++
		}
		for _, hook := range step.Hooks {
			measurement.HooksFired++
			if hook.Blocked {
				measurement.HooksBlocked++
			}
		}
	}
	return measurement
}

// Expectation is the contract for one case. Every field is optional; a zero field means
// "no constraint on this dimension", which keeps the gate definitions honest — a case
// only claims what it actually measures.
type Expectation struct {
	RequireSuccess bool
	// MaxLatency bounds the whole run.
	MaxLatency time.Duration
	// MaxTokens and MaxCostMicros bound the spend.
	MaxTokens     int64
	MaxCostMicros int64
	// MaxFailedTools bounds tolerated tool failures.
	MaxFailedTools int
	// MaxDenied bounds fence refusals: a run that needs more refusals than this is
	// asking for permissions it was not granted.
	MaxDenied int
	// MinHooksBlocked requires the guards to have actually blocked something (the
	// observability and behavior gates use it).
	MinHooksBlocked int
	// MinEscalations requires at least this many hand-offs.
	MinEscalations int
	// MinSpans requires trace coverage.
	MinSpans int
}

// Case is one evaluation case.
type Case struct {
	ID          string
	Gate        Gate
	Description string
	Expect      Expectation
}

// Suite is a versioned set of cases.
type Suite struct {
	// Version identifies the case set; a report is meaningless without it.
	Version string
	Cases   []Case
	// ConfigHash pins the harness configuration the suite was written against.
	ConfigHash string
}

// Validate rejects a malformed suite: unknown gates, duplicate ids, no cases.
func (s Suite) Validate() error {
	if strings.TrimSpace(s.Version) == "" {
		return fmt.Errorf("eval: suite version is required")
	}
	if len(s.Cases) == 0 {
		return fmt.Errorf("eval: suite has no cases")
	}
	seen := make(map[string]struct{}, len(s.Cases))
	for _, testCase := range s.Cases {
		if !ValidGate(testCase.Gate) {
			return fmt.Errorf("eval: case %q has unknown gate %q", testCase.ID, testCase.Gate)
		}
		if _, duplicate := seen[testCase.ID]; duplicate {
			return fmt.Errorf("eval: duplicate case id %q", testCase.ID)
		}
		seen[testCase.ID] = struct{}{}
	}
	return nil
}

// Verdict is the outcome of one case.
type Verdict struct {
	Pass bool
	// Failures lists the dimensions that were violated.
	Failures []string
}

// Evaluate applies the expectation to a measurement.
func (e Expectation) Evaluate(measurement Measurement) Verdict {
	var failures []string
	if e.RequireSuccess && !measurement.Success {
		failures = append(failures, "run did not succeed")
	}
	if e.MaxLatency > 0 && measurement.Latency > e.MaxLatency {
		failures = append(failures, fmt.Sprintf("latency %s > %s", measurement.Latency, e.MaxLatency))
	}
	if e.MaxTokens > 0 && measurement.Tokens > e.MaxTokens {
		failures = append(failures, fmt.Sprintf("tokens %d > %d", measurement.Tokens, e.MaxTokens))
	}
	if e.MaxCostMicros > 0 && measurement.CostMicros > e.MaxCostMicros {
		failures = append(failures, fmt.Sprintf("cost %d > %d micros", measurement.CostMicros, e.MaxCostMicros))
	}
	if measurement.FailedTools > e.MaxFailedTools {
		failures = append(failures, fmt.Sprintf("failed tools %d > %d", measurement.FailedTools, e.MaxFailedTools))
	}
	if measurement.Denied > e.MaxDenied {
		failures = append(failures, fmt.Sprintf("denied steps %d > %d", measurement.Denied, e.MaxDenied))
	}
	if measurement.HooksBlocked < e.MinHooksBlocked {
		failures = append(failures, fmt.Sprintf("hooks blocked %d < %d", measurement.HooksBlocked, e.MinHooksBlocked))
	}
	if measurement.Escalations < e.MinEscalations {
		failures = append(failures, fmt.Sprintf("escalations %d < %d", measurement.Escalations, e.MinEscalations))
	}
	if measurement.Spans < e.MinSpans {
		failures = append(failures, fmt.Sprintf("spans %d < %d", measurement.Spans, e.MinSpans))
	}
	return Verdict{Pass: len(failures) == 0, Failures: failures}
}

// CaseResult is one case's verdict plus the numbers behind it.
type CaseResult struct {
	Case        Case
	Measurement Measurement
	Verdict     Verdict
}

// GateResult aggregates the cases of one gate.
type GateResult struct {
	Gate     Gate
	Cases    int
	Passed   int
	Failures []string
}

// Score is passed/cases.
func (g GateResult) Score() float64 {
	if g.Cases == 0 {
		return 0
	}
	return float64(g.Passed) / float64(g.Cases)
}

// Report is the full run.
type Report struct {
	SuiteVersion string
	ConfigHash   string
	Gates        []GateResult
	Cases        []CaseResult
	GeneratedAt  time.Time
}

// Ready reports whether every gate has at least one case and every case passed. A gate
// with no cases is not "green", it is unmeasured — that distinction is the point of
// running seven of them.
func (r Report) Ready() bool {
	if len(r.Gates) == 0 {
		return false
	}
	for _, gate := range r.Gates {
		if gate.Cases == 0 || gate.Passed != gate.Cases {
			return false
		}
	}
	return true
}

// UnmeasuredGates lists the gates the suite does not cover.
func (r Report) UnmeasuredGates() []Gate {
	covered := make(map[Gate]bool, len(r.Gates))
	for _, gate := range r.Gates {
		if gate.Cases > 0 {
			covered[gate.Gate] = true
		}
	}
	var missing []Gate
	for _, gate := range AllGates() {
		if !covered[gate] {
			missing = append(missing, gate)
		}
	}
	return missing
}

// Run evaluates a suite against trajectories. A case without a trajectory fails with an
// explicit reason: a missing measurement is a failed case, not a skipped one.
func Run(suite Suite, trajectories []Trajectory, now time.Time) (Report, error) {
	if err := suite.Validate(); err != nil {
		return Report{}, err
	}
	byCase := make(map[string]Trajectory, len(trajectories))
	for _, trajectory := range trajectories {
		byCase[trajectory.CaseID] = trajectory
	}

	report := Report{SuiteVersion: suite.Version, ConfigHash: suite.ConfigHash, GeneratedAt: now}
	gateIndex := make(map[Gate]int)
	for _, gate := range AllGates() {
		gateIndex[gate] = len(report.Gates)
		report.Gates = append(report.Gates, GateResult{Gate: gate})
	}

	for _, testCase := range suite.Cases {
		trajectory, ok := byCase[testCase.ID]
		var measurement Measurement
		var verdict Verdict
		if !ok {
			verdict = Verdict{Pass: false, Failures: []string{"no trajectory recorded for this case"}}
		} else {
			measurement = trajectory.Summarize()
			verdict = testCase.Expect.Evaluate(measurement)
		}

		index := gateIndex[testCase.Gate]
		report.Gates[index].Cases++
		if verdict.Pass {
			report.Gates[index].Passed++
		} else {
			for _, failure := range verdict.Failures {
				report.Gates[index].Failures = append(report.Gates[index].Failures,
					testCase.ID+": "+failure)
			}
		}
		report.Cases = append(report.Cases, CaseResult{Case: testCase, Measurement: measurement, Verdict: verdict})
	}
	return report, nil
}

// Regression is one case that passed before and fails now.
type Regression struct {
	CaseID string
	Gate   Gate
	// Failures are the current violations.
	Failures []string
}

// Diff compares two reports of the same suite version.
func Diff(baseline, current Report) []Regression {
	previous := make(map[string]CaseResult, len(baseline.Cases))
	for _, result := range baseline.Cases {
		previous[result.Case.ID] = result
	}
	var regressions []Regression
	for _, result := range current.Cases {
		before, ok := previous[result.Case.ID]
		if !ok || !before.Verdict.Pass || result.Verdict.Pass {
			continue
		}
		regressions = append(regressions, Regression{
			CaseID:   result.Case.ID,
			Gate:     result.Case.Gate,
			Failures: result.Verdict.Failures,
		})
	}
	sort.Slice(regressions, func(a, b int) bool { return regressions[a].CaseID < regressions[b].CaseID })
	return regressions
}

// ReplayRunner executes one step and returns what was observed.
type ReplayRunner func(step Step) (Step, error)

// Replay re-executes a recorded trajectory. The recorded steps supply the plan (what to
// run, in order); the runner supplies the fresh observations, so a comparison measures
// the current system rather than the recording.
func Replay(recorded Trajectory, runner ReplayRunner) (Trajectory, error) {
	if runner == nil {
		return Trajectory{}, fmt.Errorf("eval: replay needs a runner")
	}
	replayed := Trajectory{CaseID: recorded.CaseID, Success: recorded.Success}
	for _, step := range recorded.Steps {
		observed, err := runner(step)
		if err != nil {
			return Trajectory{}, fmt.Errorf("eval: replay step %d (%s): %w", step.Index, step.Name, err)
		}
		observed.Index = step.Index
		if observed.Kind == "" {
			observed.Kind = step.Kind
		}
		replayed.Steps = append(replayed.Steps, observed)
	}
	return replayed, nil
}

// --- configuration as a versioned artifact ------------------------------------

// Manifest is the harness configuration captured as a testable artifact: a stable hash
// plus the flat key/value pairs an evaluation can assert on.
type Manifest struct {
	// Version is the deployment's own version label.
	Version string
	// Hash is the sha256 of the canonical (sorted-key) configuration. Two deployments
	// with the same hash are the same configuration, whatever order they were written in.
	Hash string
	// Values is the flattened configuration ("router.enabled" -> "true").
	Values map[string]string
}

// BuildManifest flattens a configuration map and hashes it.
func BuildManifest(version string, config map[string]any) (Manifest, error) {
	if strings.TrimSpace(version) == "" {
		return Manifest{}, fmt.Errorf("eval: manifest version is required")
	}
	values := make(map[string]string)
	if err := flatten("", config, values); err != nil {
		return Manifest{}, err
	}

	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	canonical := strings.Builder{}
	for _, key := range keys {
		canonical.WriteString(key)
		canonical.WriteString("=")
		canonical.WriteString(values[key])
		canonical.WriteString("\n")
	}
	sum := sha256.Sum256([]byte(canonical.String()))
	return Manifest{Version: version, Hash: hex.EncodeToString(sum[:]), Values: values}, nil
}

// flatten walks nested maps into dot-separated keys.
func flatten(prefix string, value any, out map[string]string) error {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			next := key
			if prefix != "" {
				next = prefix + "." + key
			}
			if err := flatten(next, child, out); err != nil {
				return err
			}
		}
		return nil
	case []any, []string:
		data, err := json.Marshal(typed)
		if err != nil {
			return fmt.Errorf("eval: encode %q: %w", prefix, err)
		}
		out[prefix] = string(data)
		return nil
	case nil:
		out[prefix] = ""
		return nil
	case string:
		out[prefix] = typed
		return nil
	case bool:
		out[prefix] = fmt.Sprintf("%t", typed)
		return nil
	case float64:
		out[prefix] = fmt.Sprintf("%g", typed)
		return nil
	case int:
		out[prefix] = fmt.Sprintf("%d", typed)
		return nil
	case int64:
		out[prefix] = fmt.Sprintf("%d", typed)
		return nil
	default:
		data, err := json.Marshal(typed)
		if err != nil {
			return fmt.Errorf("eval: encode %q: %w", prefix, err)
		}
		out[prefix] = string(data)
		return nil
	}
}

// Check is one assertion about the configuration.
type Check struct {
	Key string
	// Equals is the required value; empty means "only require presence".
	Equals string
	// Required makes a missing key a violation instead of a no-op.
	Required bool
	// Why documents the reason, so a failing check explains itself.
	Why string
}

// Assert runs the checks and returns the violations.
func (m Manifest) Assert(checks []Check) []string {
	var violations []string
	for _, check := range checks {
		value, present := m.Values[check.Key]
		if !present {
			if check.Required {
				violations = append(violations, fmt.Sprintf("%s is missing (%s)", check.Key, check.Why))
			}
			continue
		}
		if check.Equals != "" && value != check.Equals {
			violations = append(violations, fmt.Sprintf("%s = %q, want %q (%s)", check.Key, value, check.Equals, check.Why))
		}
	}
	return violations
}

// GateResultFor returns one gate's aggregate.
func (r Report) GateResultFor(gate Gate) (GateResult, bool) {
	for _, result := range r.Gates {
		if result.Gate == gate {
			return result, true
		}
	}
	return GateResult{}, false
}
