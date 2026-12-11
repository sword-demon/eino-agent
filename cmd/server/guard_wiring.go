package main

import (
	"fmt"
	"log/slog"
	"time"

	"eino-agent/internal/config"
	"eino-agent/internal/eval"
	"eino-agent/internal/guard"
)

// buildControlCatalog records every control the deployment actually has, with the two
// metadata fields the design requires: the failure it guards and the condition under
// which it can be removed.
//
// The catalog is built from configuration, not from a static list: registering a
// disabled control would make the inventory lie about what protects the system.
func buildControlCatalog(cfg *config.Config) (*guard.Catalog, error) {
	catalog := guard.NewCatalog()

	type entry struct {
		enabled bool
		control guard.Control
	}
	entries := []entry{
		{
			enabled: cfg.Router.Enabled,
			control: guard.Control{
				ID:      "router.filter.noise",
				Layer:   guard.LayerRouter,
				Summary: "first-stage noise screen",
				Guards:  "social chatter (\"+1\", \"LGTM\") reaches the model triage and is paid for",
				RemovableWhen: "every configured channel is a system-of-record feed with no human chatter, " +
					"so there is no noise class to filter",
			},
		},
		{
			enabled: cfg.Router.Enabled && cfg.Router.DedupeByteTTLSeconds > 0,
			control: guard.Control{
				ID:      "router.dedupe.byte",
				Layer:   guard.LayerRouter,
				Summary: "byte fingerprint dedupe",
				Guards:  "a provider resend of the same delivery runs the same task twice",
				RemovableWhen: "every channel supplies a stable delivery id and the provider performs no " +
					"transport-level retries",
			},
		},
		{
			enabled: cfg.Router.Enabled && cfg.Router.DedupeFilteredTTLSeconds > 0,
			control: guard.Control{
				ID:            "router.dedupe.filtered",
				Layer:         guard.LayerRouter,
				Summary:       "filtered-verdict replay cache",
				Guards:        "the same content is re-triaged on every retry and pays for a model call each time",
				RemovableWhen: "the triage is free (rule-only) so a repeated verdict costs nothing to recompute",
			},
		},
		{
			enabled: cfg.Router.Enabled && cfg.Router.TriageBudgetTokens > 0,
			control: guard.Control{
				ID:      "router.triage.budget",
				Layer:   guard.LayerRouter,
				Summary: "graduated triage budget breaker",
				Guards:  "a burst of events spends the whole day's triage budget before anyone notices",
				RemovableWhen: "triage runs on rules only (no per-call cost) or the provider enforces a hard " +
					"spend cap upstream",
			},
		},
		{
			enabled: cfg.Router.Enabled && cfg.Router.SemanticDedupeEnabled,
			control: guard.Control{
				ID:      "router.dedupe.semantic",
				Layer:   guard.LayerRouter,
				Summary: "semantic fingerprint dedupe",
				Guards:  "the same request arriving in different words runs twice",
				RemovableWhen: "byte dedupe already covers the observed duplicate rate, measured over a full " +
					"retention window",
			},
		},
		{
			enabled: cfg.Router.Enabled && cfg.Router.EvidenceGateEnabled,
			control: guard.Control{
				ID:      "router.evidence.gate",
				Layer:   guard.LayerRouter,
				Summary: "rule-based evidence gate",
				Guards: "a bare complaint with no stack trace, log line, request id or repro steps is sent to a " +
					"worker that can only guess",
				RemovableWhen: "channels start attaching structured evidence upstream, so every admitted report " +
					"already carries it",
			},
		},
		{
			enabled: cfg.Harness.Enabled,
			control: guard.Control{
				ID:      "harness.state.optimistic",
				Layer:   guard.LayerHarness,
				Summary: "epoch-checked state writes",
				Guards:  "two harness instances overwrite each other's session state and a step is silently lost",
				RemovableWhen: "exactly one harness instance can ever write a given session (single-writer " +
					"partitioning enforced by the scheduler)",
			},
		},
		{
			enabled: cfg.Harness.Enabled,
			control: guard.Control{
				ID:      "harness.watchdog.recovery",
				Layer:   guard.LayerHarness,
				Summary: "external watchdog with bounded recovery",
				Guards:  "a stalled session sits idle indefinitely because nothing outside it notices the silence",
				RemovableWhen: "every task is short enough that the orchestrator's own timeout covers a stall, " +
					"measured as p100 runtime well under the task deadline",
			},
		},
		{
			enabled: cfg.Guard.Enabled,
			control: guard.Control{
				ID:      "guard.fence",
				Layer:   guard.LayerSandbox,
				Summary: "default-deny permission fence",
				Guards: "a session uses a tool or device it was never granted, because absence of a denial was read " +
					"as permission",
				RemovableWhen: "the process runs one trusted session at a time with no shared tools or devices, " +
					"so there is no second principal to fence off",
			},
		},
		{
			enabled: cfg.Guard.Enabled,
			control: guard.Control{
				ID:            "guard.budget.cap",
				Layer:         guard.LayerSandbox,
				Summary:       "hard session budget cap",
				Guards:        "a runaway loop spends unbounded money because the guard degrades instead of stopping",
				RemovableWhen: "the provider itself enforces a hard account-level cap that aborts mid-run",
			},
		},
		{
			enabled: cfg.Guard.Enabled,
			control: guard.Control{
				ID:      "guard.sandbox.profile",
				Layer:   guard.LayerSandbox,
				Summary: "deployment-pinned sandbox profile",
				Guards:  "untrusted work widens its own isolation boundary, which is the same as having none",
				RemovableWhen: "all executed work is trusted first-party code, so there is no untrusted boundary " +
					"to protect",
			},
		},
	}

	for _, entry := range entries {
		if !entry.enabled {
			continue
		}
		if err := catalog.Register(entry.control); err != nil {
			return nil, fmt.Errorf("register control %s: %w", entry.control.ID, err)
		}
	}
	return catalog, nil
}

// buildSandboxProfile turns the deployment configuration into the profile tasks run
// under. Tasks cannot change it: guard.Resolve refuses a task-supplied profile.
func buildSandboxProfile(cfg config.GuardConfig) (guard.SandboxProfile, error) {
	profile := guard.SandboxProfile{
		Isolation:     guard.Isolation(cfg.SandboxIsolation),
		Network:       cfg.SandboxNetwork,
		WriteRoots:    cfg.SandboxWriteRoots,
		ReadOnlyBinds: cfg.SandboxReadOnlyBinds,
		Source:        "deployment configuration (guard.sandbox_*)",
	}
	if profile.Isolation == "" {
		profile = guard.DefaultSandboxProfile("/workspace")
	}
	if len(profile.WriteRoots) == 0 {
		profile.WriteRoots = []string{"/workspace"}
	}
	if err := profile.Validate(); err != nil {
		return guard.SandboxProfile{}, err
	}
	return profile, nil
}

// buildSessionLimiter returns the per-session hard cap. A zero cap on both dimensions
// disables it, which the catalog reflects by not registering the control.
func buildSessionLimiter(cfg config.GuardConfig) *guard.Limiter {
	if cfg.SessionTokenCap <= 0 && cfg.SessionCostCapMicros <= 0 {
		return nil
	}
	return guard.NewLimiter(guard.Cap{Tokens: cfg.SessionTokenCap, CostMicros: cfg.SessionCostCapMicros})
}

// manifestChecks are the configuration assertions a suite runs before trusting a
// report: a green run against an unsafe configuration is not evidence of readiness.
func manifestChecks() []eval.Check {
	return []eval.Check{
		{Key: "guard.enabled", Equals: "true", Required: true,
			Why: "the permission fence, budget cap and sandbox are the hard constraints"},
		{Key: "guard.sandbox_isolation", Required: true,
			Why: "execution must default to an isolated environment"},
		{Key: "router.enabled", Equals: "true", Required: true,
			Why: "the event pipeline is the system under evaluation"},
		{Key: "harness.enabled", Equals: "true", Required: true,
			Why: "long-horizon behaviour is one of the seven gates"},
	}
}

// logControlInventory writes the catalog once at boot so an operator can see which
// controls are active and which conditions would let them be removed.
func logControlInventory(catalog *guard.Catalog, logger *slog.Logger) {
	if catalog == nil {
		return
	}
	for _, entry := range catalog.Report() {
		logger.Info("control registered",
			"control", entry.Control.ID,
			"layer", string(entry.Control.Layer),
			"guards", entry.Control.Guards,
			"removable_when", entry.Control.RemovableWhen)
	}
}

// sessionGrant builds the least-privilege grant for one session: only the scopes the
// deployment allows, with an expiry so a forgotten grant does not live forever.
func sessionGrant(cfg config.GuardConfig, sessionID, deviceID string, scopes []guard.Scope) (guard.Grant, error) {
	ttl := time.Duration(cfg.FenceTTLMinutes) * time.Minute
	if ttl <= 0 {
		ttl = time.Hour
	}
	grant := guard.Grant{
		SessionID: sessionID,
		DeviceID:  deviceID,
		Scopes:    scopes,
		ExpiresAt: time.Now().Add(ttl),
		Reason:    "session grant issued by the deployment policy",
	}
	return grant, grant2Error(grant)
}

// grant2Error validates a grant without touching the fence (the fence validates too; this
// keeps the error local to construction).
func grant2Error(grant guard.Grant) error {
	if grant.SessionID == "" {
		return fmt.Errorf("guard: session id is required")
	}
	if len(grant.Scopes) == 0 {
		return fmt.Errorf("guard: no scopes requested")
	}
	return nil
}
