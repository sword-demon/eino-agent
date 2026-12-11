package main

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"eino-agent/internal/config"
	"eino-agent/internal/eval"
	"eino-agent/internal/guard"
)

// TestControlCatalogReflectsTheDeployment: registering a disabled control would make the
// inventory claim protection the system does not have.
func TestControlCatalogReflectsTheDeployment(t *testing.T) {
	off := &config.Config{}
	catalog, err := buildControlCatalog(off)
	if err != nil {
		t.Fatalf("buildControlCatalog: %v", err)
	}
	if got := len(catalog.Report()); got != 0 {
		t.Fatalf("controls = %d with everything disabled, want 0", got)
	}

	on := &config.Config{}
	on.Router.Enabled = true
	on.Router.DedupeByteTTLSeconds = 300
	on.Router.DedupeFilteredTTLSeconds = 86400
	on.Router.EvidenceGateEnabled = true
	on.Router.TriageBudgetTokens = 5000
	on.Harness.Enabled = true
	on.Guard.Enabled = true

	catalog, err = buildControlCatalog(on)
	if err != nil {
		t.Fatalf("buildControlCatalog: %v", err)
	}
	report := catalog.Report()
	if len(report) == 0 {
		t.Fatal("no controls registered for an enabled deployment")
	}
	for _, entry := range report {
		if strings.TrimSpace(entry.Control.Guards) == "" || strings.TrimSpace(entry.Control.RemovableWhen) == "" {
			t.Fatalf("control %q is missing its required metadata", entry.Control.ID)
		}
	}
	// A disabled feature must not be claimed.
	for _, entry := range report {
		if entry.Control.ID == "router.dedupe.semantic" {
			t.Fatal("semantic dedupe is registered while disabled")
		}
	}
}

func TestSandboxProfileComesFromDeployment(t *testing.T) {
	defaults := &config.Config{}
	profile, err := buildSandboxProfile(defaults.Guard)
	if err != nil {
		t.Fatalf("buildSandboxProfile: %v", err)
	}
	if profile.Network {
		t.Fatal("default sandbox allows network")
	}
	if profile.Isolation != guard.IsolationContainer {
		t.Fatalf("isolation = %q, want container", profile.Isolation)
	}

	strict := &config.Config{}
	strict.Guard.SandboxIsolation = "microvm"
	strict.Guard.SandboxWriteRoots = []string{"/data"}
	strictProfile, err := buildSandboxProfile(strict.Guard)
	if err != nil {
		t.Fatalf("buildSandboxProfile strict: %v", err)
	}
	if strictProfile.Isolation != guard.IsolationMicroVM {
		t.Fatalf("isolation = %q", strictProfile.Isolation)
	}

	invalid := &config.Config{}
	invalid.Guard.SandboxIsolation = "none"
	if _, err := buildSandboxProfile(invalid.Guard); err == nil {
		t.Fatal("an unisolated profile was accepted")
	}
}

// TestTaskCannotOverrideTheSandbox: the deployment profile wins, always.
func TestTaskCannotOverrideTheSandbox(t *testing.T) {
	cfg := &config.Config{}
	profile, err := buildSandboxProfile(cfg.Guard)
	if err != nil {
		t.Fatalf("buildSandboxProfile: %v", err)
	}
	requested := &guard.SandboxProfile{Isolation: guard.IsolationProcess, Network: true, WriteRoots: []string{"/"}}
	if _, err := guard.Resolve(profile, requested); err == nil {
		t.Fatal("a task-supplied sandbox profile was honoured")
	}
	if _, err := guard.Resolve(profile, nil); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
}

func TestSessionLimiterOnlyWhenCapped(t *testing.T) {
	uncapped := &config.Config{}
	if limiter := buildSessionLimiter(uncapped.Guard); limiter != nil {
		t.Fatal("a limiter was built without a cap")
	}

	capped := &config.Config{}
	capped.Guard.SessionTokenCap = 1000
	limiter := buildSessionLimiter(capped.Guard)
	if limiter == nil {
		t.Fatal("no limiter for a configured cap")
	}
	if err := limiter.Charge(1200, 0); err == nil {
		t.Fatal("the cap did not stop the charge")
	}
	if !limiter.Exhausted() {
		t.Fatal("the limiter did not latch")
	}
}

// TestManifestChecksCatchAnUnsafeConfiguration: a green evaluation against an unsafe
// configuration is not evidence of readiness.
func TestManifestChecksCatchAnUnsafeConfiguration(t *testing.T) {
	cfg := &config.Config{}
	cfg.Guard.Enabled = false
	cfg.Router.Enabled = true
	cfg.Harness.Enabled = true

	manifest, err := buildManifestForTest(cfg)
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	violations := manifest.Assert(manifestChecks())
	if len(violations) == 0 {
		t.Fatal("an unsafe configuration passed every assertion")
	}
	found := false
	for _, violation := range violations {
		if strings.Contains(violation, "guard.enabled") {
			found = true
		}
	}
	if !found {
		t.Fatalf("violations = %v, want the missing guard", violations)
	}
}

// buildManifestForTest flattens the configuration the same way a deployment would.
func buildManifestForTest(cfg *config.Config) (eval.Manifest, error) {
	values := map[string]any{
		"guard":   map[string]any{"enabled": cfg.Guard.Enabled},
		"router":  map[string]any{"enabled": cfg.Router.Enabled},
		"harness": map[string]any{"enabled": cfg.Harness.Enabled},
	}
	return eval.BuildManifest("test", values)
}

func TestControlInventoryLogsMetadata(t *testing.T) {
	catalog, err := buildControlCatalog(&config.Config{
		Router:  config.RouterConfig{Enabled: true, DedupeByteTTLSeconds: 300, EvidenceGateEnabled: true},
		Harness: config.HarnessConfig{Enabled: true},
		Guard:   config.GuardConfig{Enabled: true},
	})
	if err != nil {
		t.Fatalf("buildControlCatalog: %v", err)
	}
	// The logger must accept the inventory without panicking on a nil field.
	logControlInventory(catalog, slog.New(slog.NewTextHandler(io.Discard, nil)))
}
