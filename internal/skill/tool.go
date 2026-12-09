package skill

import (
	"context"
	"fmt"
	"io"
	"os"

	einoTool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"eino-agent/internal/tool"
)

// skillArgs is the read_skill input schema: exactly one name from the loaded
// list. The parameter never touches a file path (D4) — lookups go through the
// scanned skills and the stored Path.
type skillArgs struct {
	Name string `json:"name" jsonschema:"description=要读取的技能名，必须是技能清单里的名字"`
}

// skillResult is the read_skill output. Truncated mirrors the built-in read
// tools' flag; Code/Error carry the shared error envelope on failure.
type skillResult struct {
	Name      string `json:"name"`
	Content   string `json:"content,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Code      int    `json:"code,omitempty"`
	Error     string `json:"error,omitempty"`
}

// maxReadSkillBytes caps one SKILL.md read, mirroring the built-in read
// tools' byte guard against oversized files.
const maxReadSkillBytes = 4 << 20

// NewSkillTool builds the read_skill tool over the loaded skills (D3: the
// prompt carries only the name+description list; the body is read on demand).
// Lookup is whitelist-only: a name outside the list never reaches the
// filesystem, so path traversal is structurally impossible.
func NewSkillTool(skills []Skill, maxRunes int) (einoTool.InvokableTool, error) {
	if maxRunes <= 0 {
		return nil, fmt.Errorf("skill: maxRunes must be positive, got %d", maxRunes)
	}
	byName := make(map[string]Skill, len(skills))
	for _, s := range skills {
		byName[s.Name] = s
	}
	invokable, err := utils.InferTool(
		"read_skill",
		"读取一个已注册技能（SKILL.md）的完整正文，获得该类任务的步骤与方法论；先看系统提示词里的可用技能清单，需要时再调用本工具。",
		func(ctx context.Context, args skillArgs) (skillResult, error) {
			return runReadSkill(byName, maxRunes, args)
		},
	)
	if err != nil {
		return nil, err
	}
	return tool.NewObserved(invokable, "read_skill"), nil
}

func runReadSkill(byName map[string]Skill, maxRunes int, args skillArgs) (skillResult, error) {
	if args.Name == "" {
		return skillResult{Code: 400, Error: "name is required"}, nil
	}
	s, ok := byName[args.Name]
	if !ok {
		return skillResult{Code: 404, Error: fmt.Sprintf("skill %q 不在技能清单中；只允许读取清单里已注册的技能", args.Name)}, nil
	}
	data, byteTruncated, err := readBounded(s.Path)
	if err != nil {
		// The list was scanned at startup; a read failure means the file was
		// removed or rotated under us. Degrade as an error envelope, not a
		// run error (D5).
		return skillResult{Code: 500, Error: tool.Redact(fmt.Sprintf("skill %q 读取失败：%v", args.Name, err))}, nil
	}
	// SKILL.md is workspace-sourced untrusted input; the built-in read tools
	// redact before the content reaches the model, so must read_skill.
	content := tool.Redact(string(data))
	truncated := byteTruncated
	if runes := len([]rune(content)); runes > maxRunes {
		content = string([]rune(content)[:maxRunes])
		truncated = true
	}
	return skillResult{Name: s.Name, Content: content, Truncated: truncated}, nil
}

// readBounded reads the file capped at maxReadSkillBytes, mirroring the
// built-in read tools' byte guard (local copy: tool.readBounded is
// package-private and exporting it for 8 lines would leak an internal seam).
func readBounded(path string) ([]byte, bool, error) {
	file, err := os.Open(path) //nolint:gosec // path comes from the startup scan, not user input
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	truncated := info.Size() > maxReadSkillBytes
	data, err := io.ReadAll(io.LimitReader(file, maxReadSkillBytes))
	if err != nil {
		return nil, false, err
	}
	return data, truncated, nil
}

// Names renders the loaded skills as the prompt-side capability list: one
// "- name: description" line per skill. Empty input renders nothing — the
// caller appends it to the sub-agent instructions only when non-empty.
func Names(skills []Skill) string {
	if len(skills) == 0 {
		return ""
	}
	out := "\n\n可用技能（需要某类任务的步骤与方法论时，先用 read_skill 读取对应技能全文再照做）："
	for _, s := range skills {
		out += fmt.Sprintf("\n- %s: %s", s.Name, s.Description)
	}
	return out
}
