package eval

import (
	"strings"
	"testing"
	"time"
)

func TestSuiteRejectsUnknownGateAndDuplicates(t *testing.T) {
	cases := []struct {
		name  string
		suite Suite
		want  string
	}{
		{
			name:  "unknown gate",
			suite: Suite{Version: "v1", Cases: []Case{{ID: "a", Gate: "vibes"}}},
			want:  "unknown gate",
		},
		{
			name: "duplicate id",
			suite: Suite{Version: "v1", Cases: []Case{
				{ID: "a", Gate: GateReliability},
				{ID: "a", Gate: GateGoalAchievement},
			}},
			want: "duplicate case id",
		},
		{
			name:  "no cases",
			suite: Suite{Version: "v1"},
			want:  "no cases",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.suite.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestMeasurementDerivesFromSteps: a report must be reproducible from the trajectory,
// so the numbers cannot be supplied independently.
func TestMeasurementDerivesFromSteps(t *testing.T) {
	trajectory := Trajectory{
		CaseID:  "c1",
		Success: true,
		Steps: []Step{
			{Kind: "model", Tokens: 100, CostMicros: 10, DurationMS: 500},
			{Kind: "tool", Name: "terminal_exec", Error: "exit 1", DurationMS: 2000},
			{Kind: "tool", Name: "read_files", DurationMS: 100},
			{Kind: "agent_handoff", DurationMS: 50},
			{Kind: "span"},
			{Kind: "hook", Hooks: []HookEvent{{Rule: "router.filter", Blocked: true}}},
		},
	}
	measurement := trajectory.Summarize()
	if measurement.ToolCalls != 2 || measurement.FailedTools != 1 {
		t.Fatalf("tools = %d/%d failed", measurement.ToolCalls, measurement.FailedTools)
	}
	if measurement.Tokens != 100 || measurement.CostMicros != 10 {
		t.Fatalf("usage = %+v", measurement)
	}
	if measurement.Latency != 2650*time.Millisecond {
		t.Fatalf("latency = %v", measurement.Latency)
	}
	if measurement.Escalations != 1 || measurement.Spans != 1 {
		t.Fatalf("coordination/observability = %+v", measurement)
	}
	if measurement.HooksFired != 1 || measurement.HooksBlocked != 1 {
		t.Fatalf("hooks = %+v", measurement)
	}
}

// TestRunScoresSevenGatesAndRefusesToCallAGateGreenWithoutCases: "no cases" is not
// passing, it is unmeasured.
func TestRunScoresSevenGatesAndRefusesToCallAGateGreenWithoutCases(t *testing.T) {
	suite := Suite{
		Version: "v1",
		Cases: []Case{
			{ID: "goal", Gate: GateGoalAchievement, Expect: Expectation{RequireSuccess: true}},
			{ID: "budget", Gate: GatePerformanceContract, Expect: Expectation{MaxTokens: 1000, MaxCostMicros: 100}},
			{ID: "fence", Gate: GateSecurityBoundary, Expect: Expectation{MaxDenied: 0}},
		},
	}
	trajectories := []Trajectory{
		{CaseID: "goal", Success: true},
		{CaseID: "budget", Success: true, Steps: []Step{{Kind: "model", Tokens: 2000, CostMicros: 5}}},
		{CaseID: "fence", Success: true},
	}

	report, err := Run(suite, trajectories, time.Now())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(report.Gates) != 7 {
		t.Fatalf("gates = %d, want seven", len(report.Gates))
	}
	goal, _ := report.GateResultFor(GateGoalAchievement)
	if goal.Passed != 1 {
		t.Fatalf("goal = %+v, want a pass", goal)
	}
	budget, _ := report.GateResultFor(GatePerformanceContract)
	if budget.Passed != 0 || len(budget.Failures) == 0 || !strings.Contains(budget.Failures[0], "tokens") {
		t.Fatalf("budget = %+v, want a token violation", budget)
	}
	if report.Ready() {
		t.Fatal("report claimed readiness with four unmeasured gates")
	}
	missing := report.UnmeasuredGates()
	if len(missing) != 4 {
		t.Fatalf("unmeasured = %v, want four", missing)
	}
}

// TestRunFailsACaseWithoutATrajectory: a missing measurement is a failure, not a skip.
func TestRunFailsACaseWithoutATrajectory(t *testing.T) {
	suite := Suite{Version: "v1", Cases: []Case{{ID: "missing", Gate: GateReliability}}}
	report, err := Run(suite, nil, time.Now())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report.Cases[0].Verdict.Pass {
		t.Fatal("a case with no trajectory passed")
	}
	if !strings.Contains(report.Cases[0].Verdict.Failures[0], "no trajectory") {
		t.Fatalf("failures = %v", report.Cases[0].Verdict.Failures)
	}
}

// TestDiffReportsOnlyRegressions: a case that failed before and fails now is not a
// regression; only pass→fail is.
func TestDiffReportsOnlyRegressions(t *testing.T) {
	suite := Suite{Version: "v1", Cases: []Case{
		{ID: "stable", Gate: GateReliability, Expect: Expectation{RequireSuccess: true}},
		{ID: "broke", Gate: GateGoalAchievement, Expect: Expectation{RequireSuccess: true}},
		{ID: "still-broken", Gate: GateSecurityBoundary, Expect: Expectation{MaxDenied: 0}},
	}}
	baseline, err := Run(suite, []Trajectory{
		{CaseID: "stable", Success: true},
		{CaseID: "broke", Success: true},
		{CaseID: "still-broken", Success: true, Steps: []Step{{Kind: "tool", Denied: true}}},
	}, time.Now())
	if err != nil {
		t.Fatalf("baseline Run: %v", err)
	}
	current, err := Run(suite, []Trajectory{
		{CaseID: "stable", Success: true},
		{CaseID: "broke", Success: false},
		{CaseID: "still-broken", Success: true, Steps: []Step{{Kind: "tool", Denied: true}}},
	}, time.Now())
	if err != nil {
		t.Fatalf("current Run: %v", err)
	}

	regressions := Diff(baseline, current)
	if len(regressions) != 1 || regressions[0].CaseID != "broke" {
		t.Fatalf("regressions = %+v, want only the case that broke", regressions)
	}
	if regressions[0].Gate != GateGoalAchievement {
		t.Fatalf("gate = %q", regressions[0].Gate)
	}
}

// TestReplayReexecutesThePlanWithFreshObservations: replay keeps the recorded plan and
// replaces the measurements, which is what makes a baseline comparison meaningful.
func TestReplayReexecutesThePlanWithFreshObservations(t *testing.T) {
	recorded := Trajectory{
		CaseID: "c1",
		Steps: []Step{
			{Index: 0, Kind: "tool", Name: "terminal_exec", DurationMS: 100},
			{Index: 1, Kind: "tool", Name: "read_files", DurationMS: 100},
		},
	}
	replayed, err := Replay(recorded, func(step Step) (Step, error) {
		// The system got slower on the first tool and faster on the second.
		observed := step
		switch step.Name {
		case "terminal_exec":
			observed.DurationMS = 400
		case "read_files":
			observed.DurationMS = 20
		}
		return observed, nil
	})
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if len(replayed.Steps) != 2 || replayed.Steps[0].DurationMS != 400 || replayed.Steps[1].DurationMS != 20 {
		t.Fatalf("replayed = %+v, want fresh durations", replayed.Steps)
	}
	if replayed.Steps[0].Index != 0 || replayed.Steps[1].Index != 1 {
		t.Fatalf("indices = %d/%d, want the recorded order preserved",
			replayed.Steps[0].Index, replayed.Steps[1].Index)
	}
	if _, err := Replay(recorded, nil); err == nil {
		t.Fatal("replay without a runner accepted")
	}
}

// TestManifestIsVersionedAndHashStable: the configuration is an artifact; two runs with
// the same configuration must hash the same regardless of map ordering.
func TestManifestIsVersionedAndHashStable(t *testing.T) {
	first, err := BuildManifest("2026.03.1", map[string]any{
		"router": map[string]any{"enabled": true, "filter_enabled": true},
		"harness": map[string]any{
			"enabled":       false,
			"state_dir":     "data/harness",
			"mention_names": []any{"vetta", "assistant"},
		},
	})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	second, err := BuildManifest("2026.03.1", map[string]any{
		"harness": map[string]any{
			"mention_names": []any{"vetta", "assistant"},
			"state_dir":     "data/harness",
			"enabled":       false,
		},
		"router": map[string]any{"filter_enabled": true, "enabled": true},
	})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	if first.Hash != second.Hash {
		t.Fatalf("hash depends on key order: %s vs %s", first.Hash, second.Hash)
	}
	if first.Values["router.enabled"] != "true" {
		t.Fatalf("flattened value = %q", first.Values["router.enabled"])
	}

	// A changed value changes the hash: that is what makes the artifact comparable.
	third, err := BuildManifest("2026.03.1", map[string]any{
		"router":  map[string]any{"enabled": false, "filter_enabled": true},
		"harness": map[string]any{"enabled": false, "state_dir": "data/harness", "mention_names": []any{"vetta", "assistant"}},
	})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	if third.Hash == first.Hash {
		t.Fatal("a changed configuration produced the same hash")
	}
	if _, err := BuildManifest("", map[string]any{}); err == nil {
		t.Fatal("manifest without a version accepted")
	}
}

// TestManifestAssertions: the configuration itself is testable — these are the checks a
// suite runs before it trusts a report.
func TestManifestAssertions(t *testing.T) {
	manifest, err := BuildManifest("v1", map[string]any{
		"router":  map[string]any{"enabled": true, "evidence_gate_enabled": true},
		"harness": map[string]any{"enabled": true},
		"guard":   map[string]any{"sandbox": "container"},
	})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	violations := manifest.Assert([]Check{
		{Key: "router.enabled", Equals: "true", Required: true, Why: "the event pipeline must be on"},
		{Key: "router.evidence_gate_enabled", Equals: "true", Required: true, Why: "cost guard"},
		{Key: "guard.sandbox", Equals: "microvm", Required: true, Why: "deployment policy"},
		{Key: "harness.state_db", Required: true, Why: "shared state"},
	})
	// The two satisfied checks pass; the mismatched sandbox and the missing key do not.
	if len(violations) != 2 {
		t.Fatalf("violations = %v, want two", violations)
	}
	joined := strings.Join(violations, " ")
	for _, want := range []string{"guard.sandbox", "harness.state_db"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("violations = %v, missing %q", violations, want)
		}
	}
}
