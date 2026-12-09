package skill

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(os.Stderr, nil)) }

func writeSkill(t *testing.T, dir, name, content string) {
	t.Helper()
	sub := filepath.Join(dir, name)
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadMixedValidity(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, dir, "go-review", "---\nname: go-review\ndescription: \"如何评审 Go 代码\"\n---\n\n正文步骤。\n")
	writeSkill(t, dir, "no-fence", "没有 frontmatter 的普通 Markdown。\n")
	writeSkill(t, dir, "missing-desc", "---\nname: missing-desc\n---\n正文\n")
	writeSkill(t, dir, "name-mismatch", "---\nname: other\ndescription: 目录与名字不一致\n---\n正文\n")
	writeSkill(t, dir, "unterminated", "---\nname: unterminated\ndescription: 没有结束围栏\n")

	skills, err := Load(dir, testLogger())
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(skills) != 1 {
		t.Fatalf("skills = %+v, want only go-review", skills)
	}
	s := skills[0]
	if s.Name != "go-review" || s.Description != "如何评审 Go 代码" {
		t.Fatalf("skill = %+v", s)
	}
	if s.Path != filepath.Join(dir, "go-review", "SKILL.md") {
		t.Fatalf("path = %s", s.Path)
	}
}

func TestLoadSortedByName(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, dir, "zeta", "---\nname: zeta\ndescription: z\n---\n")
	writeSkill(t, dir, "alpha", "---\nname: alpha\ndescription: a\n---\n")
	writeSkill(t, dir, "mid", "---\nname: mid\ndescription: m\n---\n")
	skills, err := Load(dir, testLogger())
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	got := make([]string, 0, len(skills))
	for _, s := range skills {
		got = append(got, s.Name)
	}
	if got[0] != "alpha" || got[1] != "mid" || got[2] != "zeta" {
		t.Fatalf("order = %v, want alpha/mid/zeta", got)
	}
}

func TestLoadMissingDir(t *testing.T) {
	skills, err := Load(filepath.Join(t.TempDir(), "absent"), testLogger())
	if err != nil {
		t.Fatalf("missing dir should be feature-off, got error: %v", err)
	}
	if skills != nil {
		t.Fatalf("skills = %+v, want nil", skills)
	}
}

func TestLoadSkipsNonSkillEntries(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, dir, "real", "---\nname: real\ndescription: r\n---\n")
	// 顶层散文件、没有 SKILL.md 的子目录、嵌套一层的 SKILL.md 都不算技能。
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "empty-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(dir, "nested", "deep")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "SKILL.md"), []byte("---\nname: nested\ndescription: n\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skills, err := Load(dir, testLogger())
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(skills) != 1 || skills[0].Name != "real" {
		t.Fatalf("skills = %+v, want only real", skills)
	}
}
