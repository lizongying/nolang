package pkg

import (
	"os"
	"path/filepath"
	"testing"
)

// astDepKey 與 SplitDepSpec 對 'nogit:v0.1.40@github.com/lizongying/notools' 的產物一致。
const astDepKey = "nogit@github.com/lizongying/notools"

func TestResolveASTWorkspaceOverrideToolName(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	localDir := filepath.Join(root, "local-nogit")
	if err := os.MkdirAll(localDir, 0755); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceNoml(t, root, map[string]string{"nogit": "/local-nogit"})

	dir, found, err := ResolveASTWorkspaceOverride(astDepKey, root)
	if err != nil || !found {
		t.Fatalf("tool-name override: found=%v err=%v", found, err)
	}
	if want, _ := filepath.EvalSymlinks(localDir); dir != want {
		t.Fatalf("dir = %q, want %q", dir, want)
	}
}

func TestResolveASTWorkspaceOverrideFullKey(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	localDir := filepath.Join(root, "local-nogit")
	if err := os.MkdirAll(localDir, 0755); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceNoml(t, root, map[string]string{astDepKey: "/local-nogit"})

	dir, found, err := ResolveASTWorkspaceOverride(astDepKey, root)
	if err != nil || !found {
		t.Fatalf("full-key override: found=%v err=%v", found, err)
	}
	if want, _ := filepath.EvalSymlinks(localDir); dir != want {
		t.Fatalf("dir = %q, want %q", dir, want)
	}
}

func TestResolveASTWorkspaceOverrideMissingDirFallsBack(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	// 映射 key 存在，但目標目錄不存在 → found=false（退化到 ast.zip）。
	writeWorkspaceNoml(t, root, map[string]string{"nogit": "/does-not-exist"})

	_, found, err := ResolveASTWorkspaceOverride(astDepKey, root)
	if err != nil {
		t.Fatalf("missing dir must not be an error: %v", err)
	}
	if found {
		t.Fatal("missing dir must report not-found (fallback to ast.zip)")
	}
}

func TestResolveASTWorkspaceOverrideCycleIsHardError(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	a := filepath.Join(root, "a")
	b := filepath.Join(root, "b")
	if err := os.MkdirAll(a, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(b, 0755); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceNoml(t, root, map[string]string{"nogit": "/a"})
	writeWorkspaceNoml(t, a, map[string]string{"nogit": filepath.Join(root, "b")})
	writeWorkspaceNoml(t, b, map[string]string{"nogit": a})

	_, _, err := ResolveASTWorkspaceOverride(astDepKey, root)
	if err == nil {
		t.Fatal("circular workspace mapping must be a hard error")
	}
}

func TestResolveASTWorkspaceOverrideIgnoresRepoShortName(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	localDir := filepath.Join(root, "local-nogit")
	if err := os.MkdirAll(localDir, 0755); err != nil {
		t.Fatal(err)
	}
	// repo 短名 notools 的映射不得串味到 AST 鍵 nogit@...。
	writeWorkspaceNoml(t, root, map[string]string{"notools": "/local-nogit"})

	_, found, err := ResolveASTWorkspaceOverride(astDepKey, root)
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("repo short name 'notools' must not match AST dependency key")
	}
}

func TestResolveASTWorkspaceOverrideNonASTKey(t *testing.T) {
	root := t.TempDir()
	writeWorkspaceNoml(t, root, map[string]string{"foo": "/bar"})
	_, found, err := ResolveASTWorkspaceOverride("github.com/o/r", root)
	if err != nil || found {
		t.Fatalf("non-AST key: found=%v err=%v", found, err)
	}
}
