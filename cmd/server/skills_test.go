package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"eino-agent/internal/skill"
)

// TestLoadSkillsMissingDirIsNilRegistry pins the feature-off state: no
// skills/ directory means a nil registry, no prompt section.
func TestLoadSkillsMissingDirIsNilRegistry(t *testing.T) {
	registry := loadSkills(t.TempDir(), mcpTestLogger())
	if registry != nil {
		t.Fatalf("registry = %+v, want nil (feature off)", registry)
	}
	if got := skillSection(registry); got != "" {
		t.Fatalf("skillSection = %q, want empty", got)
	}
}

// TestLoadSkillsAndSection covers the wired path: a valid SKILL.md produces a
// non-nil registry whose section lands on both sub-agent instructions.
func TestLoadSkillsAndSection(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "skills", "go-review")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: go-review\ndescription: \"评审步骤\"\n---\n正文"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	registry := loadSkills(root, mcpTestLogger())
	if registry == nil {
		t.Fatal("registry = nil, want non-nil")
	}
	section := skillSection(registry)
	if section == "" {
		t.Fatal("skillSection = empty, want rendered list")
	}
	if want := "- go-review: 评审步骤"; !strings.Contains(section, want) {
		t.Fatalf("section = %q, want substring %q", section, want)
	}

	// The registry satisfies the httpx dependency seam.
	var deps httpxDepsSkills = registry
	if len(deps.List()) != 1 || deps.List()[0].Name != "go-review" {
		t.Fatalf("deps.List() = %+v", deps.List())
	}
}

// TestSkillToolWiring builds the tool the same way run() does and pins the
// constructor wiring (maxRunes comes from cfg.Tools.ReadMaxChars).
func TestSkillToolWiring(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "skills", "tiny")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: tiny\ndescription: t\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	registry := loadSkills(root, mcpTestLogger())
	if registry == nil {
		t.Fatal("registry = nil")
	}
	if _, err := skill.NewSkillTool(registry.List(), 100); err != nil {
		t.Fatalf("build tool: %v", err)
	}
	// The config path guarantees ReadMaxChars is validated positive; a zero
	// value would fail fast here (guarded by NewSkillTool).
	if _, err := skill.NewSkillTool(registry.List(), 0); err == nil {
		t.Fatal("zero maxRunes: want error")
	}
}
