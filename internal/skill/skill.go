// Package skill scans workspace SKILL.md files (Claude Code format) and
// exposes them as a loadable list. Parsing failures skip the file with a
// warning — one bad skill must not block the service (spec D5).
package skill

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Skill is one scanned SKILL.md. Path is the file's absolute location; it is
// handed to readers directly and never derived from user input (D4).
type Skill struct {
	Name        string
	Description string
	Path        string
}

const skillFileName = "SKILL.md"

// Registry is the loaded skill set: what the prompt injection, the read_skill
// tool and the status endpoint all render from. A nil *Registry is the
// feature-off state and safe to call List on.
type Registry struct {
	skills []Skill
}

// NewRegistry bundles the scanned skills; nil means none loaded.
func NewRegistry(skills []Skill) *Registry {
	if len(skills) == 0 {
		return nil
	}
	copied := make([]Skill, len(skills))
	copy(copied, skills)
	return &Registry{skills: copied}
}

// List returns the scanned skills sorted by name (Load's order).
func (r *Registry) List() []Skill {
	if r == nil {
		return nil
	}
	out := make([]Skill, len(r.skills))
	copy(out, r.skills)
	return out
}

// Load scans dir for skills/<name>/SKILL.md and parses each file's YAML
// frontmatter (the flat name/description pair only, see D6). A missing or
// empty dir yields a nil slice and nil error — no skills configured is the
// feature-off state. Invalid files are skipped with a Warn (a nil logger
// just skips the warning, mirroring internal/mcp); valid ones are returned
// sorted by name for deterministic prompts and tests.
func Load(dir string, logger *slog.Logger) ([]Skill, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read skills dir %s: %w", dir, err)
	}
	warn := func(msg string, path string, err error) {
		if logger != nil {
			logger.Warn(msg, "path", path, "error", err)
		}
	}
	var skills []Skill
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name(), skillFileName)
		data, err := os.ReadFile(path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				warn("skill file unreadable; skipping", path, err)
			}
			continue
		}
		name, description, err := parseFrontmatter(string(data), entry.Name())
		if err != nil {
			warn("skill frontmatter invalid; skipping", path, err)
			continue
		}
		skills = append(skills, Skill{Name: name, Description: description, Path: path})
	}
	sort.Slice(skills, func(i, j int) bool { return skills[i].Name < skills[j].Name })
	return skills, nil
}

// parseFrontmatter extracts the flat name/description pair from the "---"
// fenced block at the file head and enforces name == dirName (D1).
func parseFrontmatter(content, dirName string) (name, description string, err error) {
	lines := strings.Split(content, "\n")
	if strings.TrimSpace(lines[0]) != "---" {
		return "", "", errors.New("missing frontmatter fence")
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return "", "", errors.New("unterminated frontmatter fence")
	}
	for _, line := range lines[1:end] {
		key, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		switch strings.TrimSpace(key) {
		case "name":
			name = value
		case "description":
			description = value
		}
	}
	if name == "" || description == "" {
		return "", "", errors.New("frontmatter needs non-empty name and description")
	}
	if name != dirName {
		return "", "", fmt.Errorf("frontmatter name %q must equal directory name %q", name, dirName)
	}
	return name, description, nil
}
