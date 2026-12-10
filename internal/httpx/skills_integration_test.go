package httpx_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
	"eino-agent/internal/skill"
)

func TestSkillsEndpoint(t *testing.T) {
	deps := httpx.Deps{
		WorkspaceRoot: t.TempDir(),
		Logger:        ragTestLogger(),
		Skills: skill.NewRegistry([]skill.Skill{
			{Name: "go-review", Description: "评审 Go 代码的步骤", Path: "/tmp/x/SKILL.md"},
			{Name: "adr-writing", Description: "写 ADR 的模板", Path: "/tmp/y/SKILL.md"},
		}),
	}
	router, _ := httpx.NewRouter(deps)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/skills", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d", w.Code)
	}
	var envelope struct {
		Code    int              `json:"code"`
		Message string           `json:"message"`
		Data    dto.SkillsResult `json:"data"`
		TraceID string           `json:"trace_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if envelope.Code != 0 || len(envelope.Data.Skills) != 2 {
		t.Fatalf("envelope = %+v", envelope)
	}
	if envelope.Message != "ok" || envelope.TraceID == "" {
		t.Fatalf("envelope message = %q trace_id = %q, want ok and non-empty", envelope.Message, envelope.TraceID)
	}
	first := envelope.Data.Skills[0]
	if first.Name != "go-review" || first.Description != "评审 Go 代码的步骤" {
		t.Fatalf("first = %+v", first)
	}
	second := envelope.Data.Skills[1]
	if second.Name != "adr-writing" || second.Description != "写 ADR 的模板" {
		t.Fatalf("second = %+v", second)
	}
}

func TestSkillsNotMountedWithoutDeps(t *testing.T) {
	// nil Deps.Skills means the endpoint is not registered (404) — the
	// feature is off without scanned skills.
	router, _ := httpx.NewRouter(httpx.Deps{WorkspaceRoot: t.TempDir(), Logger: ragTestLogger()})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/skills", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("code = %d, want 404 (route must not be registered without skills deps)", w.Code)
	}
}
