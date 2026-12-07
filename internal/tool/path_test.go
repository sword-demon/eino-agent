package tool

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveAcceptsPathsInsideWorkspace(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "internal", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "internal", "app", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ws, err := NewWorkspace(root, DefaultLimits())
	if err != nil {
		t.Fatalf("new workspace: %v", err)
	}
	root = ws.Root()

	cases := []struct {
		name string
		base string
		path string
		want string
	}{
		{name: "default root", base: "", path: "", want: root},
		{name: "relative file", base: "", path: "internal/app/main.go", want: filepath.Join(root, "internal", "app", "main.go")},
		{name: "relative to base", base: "internal", path: "app/main.go", want: filepath.Join(root, "internal", "app", "main.go")},
		{name: "clean dot dot", base: "", path: "internal/../internal/app/main.go", want: filepath.Join(root, "internal", "app", "main.go")},
		{name: "absolute inside", base: "", path: filepath.Join(root, "internal", "app", "main.go"), want: filepath.Join(root, "internal", "app", "main.go")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ws.Resolve(tc.base, tc.path)
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if got != tc.want {
				t.Fatalf("resolved = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveRejectsPathsOutsideWorkspace(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "internal"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root), filepath.Join(root, "inside-link")); err != nil {
		t.Fatal(err)
	}

	ws, err := NewWorkspace(root, DefaultLimits())
	if err != nil {
		t.Fatalf("new workspace: %v", err)
	}
	root = ws.Root()

	cases := []struct {
		name string
		base string
		path string
	}{
		{name: "parent traversal", base: "", path: "../secret.txt"},
		{name: "nested traversal", base: "internal", path: "../../secret.txt"},
		{name: "absolute outside", base: "", path: filepath.Join(outside, "secret.txt")},
		{name: "symlink escape", base: "", path: "escape/secret.txt"},
		{name: "symlink escape absolute", base: "", path: filepath.Join(root, "escape", "secret.txt")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ws.Resolve(tc.base, tc.path)
			if !errors.Is(err, ErrOutsideWorkspace) {
				t.Fatalf("error = %v, want ErrOutsideWorkspace", err)
			}
		})
	}

	if _, err := ws.Resolve("", "inside-link"); err != nil {
		t.Fatalf("symlink inside workspace must be allowed: %v", err)
	}

	alias := filepath.Join(t.TempDir(), "workspace-alias")
	if err := os.Symlink(ws.Root(), alias); err != nil {
		t.Fatal(err)
	}
	got, err := ws.Resolve("", filepath.Join(alias, "inside-link"))
	if err != nil {
		t.Fatalf("absolute symlink alias inside workspace must be allowed: %v", err)
	}
	if got != ws.Root() {
		t.Fatalf("resolved alias = %q, want %q", got, ws.Root())
	}
}

func TestNewWorkspaceRejectsFilesystemRoot(t *testing.T) {
	if _, err := NewWorkspace(string(filepath.Separator), DefaultLimits()); err == nil {
		t.Fatal("filesystem root must be rejected")
	}
}
