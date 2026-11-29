package pkg

import (
	"path/filepath"
	"testing"
)

// TestResolveWorkspaceAlias_ByName 釘住「不必註冊到 workspace.noml」：
// 套件自己的 package.noml name 就足以讓 `# name/path` 被解析到套件目錄。
func TestResolveWorkspaceAlias_ByName(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	writeFile(t, filepath.Join(root, WorkspaceFileName), "{}\n")
	writeFileInDir(t, filepath.Join(root, "example", "nosql", PackageManifestName),
		"{ name: 'nosql' }\n")

	got, ok := ResolveWorkspaceAlias("nosql", root)
	if !ok {
		t.Fatal("package.noml name must resolve without a workspace.noml entry")
	}
	want := filepath.Join(root, "example", "nosql")
	if got != want {
		t.Fatalf("ResolveWorkspaceAlias(nosql) = %q, want %q", got, want)
	}
}

// TestResolveWorkspaceAlias_ExplicitWins 顯式 workspace.noml 映射優先於
// package.noml name 掃描；這也是同名包消歧的手段。
func TestResolveWorkspaceAlias_ExplicitWins(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	writeFile(t, filepath.Join(root, WorkspaceFileName), "{\n  pkg: '/chosen'\n}\n")
	writeFileInDir(t, filepath.Join(root, "chosen", PackageManifestName), "{ name: 'pkg' }\n")
	writeFileInDir(t, filepath.Join(root, "other", PackageManifestName), "{ name: 'pkg' }\n")

	got, ok := ResolveWorkspaceAlias("pkg", root)
	if !ok {
		t.Fatal("explicit mapping must resolve")
	}
	want := filepath.Join(root, "chosen")
	if got != want {
		t.Fatalf("explicit mapping must win: got %q, want %q", got, want)
	}
}

// TestResolveWorkspaceAlias_DuplicateNameDeterministic 同名包（無顯式映射）
// 取排序後第一個，保證結果確定不隨 WalkDir 順序波動。
func TestResolveWorkspaceAlias_DuplicateNameDeterministic(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	writeFile(t, filepath.Join(root, WorkspaceFileName), "{}\n")
	writeFileInDir(t, filepath.Join(root, "z-last", PackageManifestName), "{ name: 'dup' }\n")
	writeFileInDir(t, filepath.Join(root, "a-first", PackageManifestName), "{ name: 'dup' }\n")

	got, ok := ResolveWorkspaceAlias("dup", root)
	if !ok {
		t.Fatal("duplicate name must still resolve")
	}
	want := filepath.Join(root, "a-first")
	if got != want {
		t.Fatalf("duplicate name must pick sorted-first: got %q, want %q", got, want)
	}
}

// TestResolveWorkspaceAlias_SkipsTmp 臨時目錄（含 worktree）不參與 name 掃描。
func TestResolveWorkspaceAlias_SkipsTmp(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	writeFile(t, filepath.Join(root, WorkspaceFileName), "{}\n")
	writeFileInDir(t, filepath.Join(root, "tmp", "hidden", PackageManifestName), "{ name: 'hidden' }\n")

	if got, ok := ResolveWorkspaceAlias("hidden", root); ok {
		t.Fatalf("tmp directory must be skipped, got %q", got)
	}
}

// TestResolveWorkspaceAlias_NotFound 沒有映射也沒有同名 package.noml 時回報 false。
func TestResolveWorkspaceAlias_NotFound(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	writeFile(t, filepath.Join(root, WorkspaceFileName), "{}\n")
	writeFileInDir(t, filepath.Join(root, "foo", PackageManifestName), "{ name: 'foo' }\n")

	if got, ok := ResolveWorkspaceAlias("bar", root); ok {
		t.Fatalf("unknown alias must not resolve, got %q", got)
	}
}
