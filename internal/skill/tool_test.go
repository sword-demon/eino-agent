package skill

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSkillFull(t *testing.T, dir, name, description, body string) Skill {
	t.Helper()
	sub := filepath.Join(dir, name)
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(sub, skillFileName)
	content := "---\nname: " + name + "\ndescription: \"" + description + "\"\n---\n" + body
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return Skill{Name: name, Description: description, Path: path}
}

func TestReadSkillHit(t *testing.T) {
	dir := t.TempDir()
	s := writeSkillFull(t, dir, "go-review", "评审步骤", "\n第一步：看 go.mod。\n第二步：看 main.go。\n")
	invokable, err := NewSkillTool([]Skill{s}, 10000)
	if err != nil {
		t.Fatalf("build tool: %v", err)
	}
	raw, err := invokable.InvokableRun(context.Background(), `{"name":"go-review"}`)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	var result skillResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if result.Error != "" || result.Code != 0 {
		t.Fatalf("result = %+v, want clean hit", result)
	}
	if !strings.Contains(result.Content, "第一步：看 go.mod") {
		t.Fatalf("content = %q, want body", result.Content)
	}
	// 正文包含 frontmatter 全文（SKILL.md 原样返回）。
	if !strings.Contains(result.Content, "description") {
		t.Fatalf("content = %q, want raw file including frontmatter", result.Content)
	}
}

func TestReadSkillMissIsEnvelope(t *testing.T) {
	dir := t.TempDir()
	s := writeSkillFull(t, dir, "real", "r", "body")
	invokable, err := NewSkillTool([]Skill{s}, 10000)
	if err != nil {
		t.Fatalf("build tool: %v", err)
	}
	for _, name := range []string{"nope", "../escape", "/etc/passwd", "real/../real"} {
		raw, err := invokable.InvokableRun(context.Background(), `{"name":`+quoteJSON(name)+`}`)
		if err != nil {
			t.Fatalf("run(%q): %v — whitelist miss must not error the run", name, err)
		}
		var result skillResult
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatalf("decode(%q): %v", name, err)
		}
		if result.Code == 0 || result.Error == "" {
			t.Fatalf("name %q: result = %+v, want error envelope", name, result)
		}
		if result.Content != "" {
			t.Fatalf("name %q: content = %q, want empty", name, result.Content)
		}
	}
}

func TestReadSkillEmptyName(t *testing.T) {
	dir := t.TempDir()
	s := writeSkillFull(t, dir, "real", "r", "body")
	invokable, err := NewSkillTool([]Skill{s}, 10000)
	if err != nil {
		t.Fatalf("build tool: %v", err)
	}
	raw, err := invokable.InvokableRun(context.Background(), `{"name":""}`)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	var result skillResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if result.Code != 400 || result.Error == "" {
		t.Fatalf("result = %+v, want 400 envelope", result)
	}
}

func TestReadSkillTruncates(t *testing.T) {
	dir := t.TempDir()
	s := writeSkillFull(t, dir, "long", "长技能", strings.Repeat("很长的正文。", 100))
	invokable, err := NewSkillTool([]Skill{s}, 20)
	if err != nil {
		t.Fatalf("build tool: %v", err)
	}
	raw, err := invokable.InvokableRun(context.Background(), `{"name":"long"}`)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	var result skillResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !result.Truncated {
		t.Fatalf("result = %+v, want truncated", result)
	}
	if runes := len([]rune(result.Content)); runes > 20 {
		t.Fatalf("content runes = %d, want <= 20", runes)
	}
}

func TestReadSkillBadJSONDegrades(t *testing.T) {
	dir := t.TempDir()
	s := writeSkillFull(t, dir, "real", "r", "body")
	invokable, err := NewSkillTool([]Skill{s}, 10000)
	if err != nil {
		t.Fatalf("build tool: %v", err)
	}
	// 非法 JSON 参数：observed 包装必须降级为错误信封，不能 error 出 run。
	raw, err := invokable.InvokableRun(context.Background(), `{"name":`)
	if err != nil {
		t.Fatalf("run: %v — bad JSON must degrade, not error", err)
	}
	var envelope struct {
		Error string `json:"error"`
		Code  int    `json:"code"`
	}
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	if envelope.Code == 0 || envelope.Error == "" {
		t.Fatalf("envelope = %+v, want error envelope", envelope)
	}
}

func TestNewSkillToolRejectsNonPositiveLimit(t *testing.T) {
	dir := t.TempDir()
	s := writeSkillFull(t, dir, "real", "r", "body")
	for _, limit := range []int{0, -1} {
		if _, err := NewSkillTool([]Skill{s}, limit); err == nil {
			t.Fatalf("limit %d: want fail-fast error", limit)
		}
	}
}

func TestReadSkillFileRemoved(t *testing.T) {
	dir := t.TempDir()
	s := writeSkillFull(t, dir, "gone", "g", "body")
	if err := os.Remove(s.Path); err != nil {
		t.Fatal(err)
	}
	invokable, err := NewSkillTool([]Skill{s}, 10000)
	if err != nil {
		t.Fatalf("build tool: %v", err)
	}
	raw, err := invokable.InvokableRun(context.Background(), `{"name":"gone"}`)
	if err != nil {
		t.Fatalf("run: %v — file removal must degrade, not error", err)
	}
	var result skillResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if result.Code != 500 || result.Error == "" {
		t.Fatalf("result = %+v, want 500 envelope", result)
	}
}

func TestNamesRenders(t *testing.T) {
	if got := Names(nil); got != "" {
		t.Fatalf("Names(nil) = %q, want empty", got)
	}
	if got := Names([]Skill{}); got != "" {
		t.Fatalf("Names(empty) = %q, want empty", got)
	}
	got := Names([]Skill{
		{Name: "go-review", Description: "评审 Go 代码的步骤"},
		{Name: "adr-writing", Description: "写 ADR 的模板"},
	})
	for _, want := range []string{"- go-review: 评审 Go 代码的步骤", "- adr-writing: 写 ADR 的模板", "read_skill"} {
		if !strings.Contains(got, want) {
			t.Fatalf("rendered = %q, want substring %q", got, want)
		}
	}
}

func quoteJSON(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}
