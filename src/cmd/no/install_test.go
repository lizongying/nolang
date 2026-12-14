package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestVersionedBinaryName(t *testing.T) {
	cases := []struct {
		name, version, goos, want string
	}{
		{"nocalc", "v0.1.5", "darwin", "nocalc-v0.1.5"},
		{"nocalc", "v0.1.5", "windows", "nocalc-v0.1.5"},
		{"nocalc.exe", "v0.1.5", "windows", "nocalc-v0.1.5.exe"},
		{"nocalc.exe", "v0.1.5", "darwin", "nocalc.exe-v0.1.5"},
		{"nogit", "../evil", "linux", "nogit-.._evil"},
		{"nocalc", "v0.1.5+meta", "linux", "nocalc-v0.1.5+meta"},
	}
	for _, tc := range cases {
		if got := versionedBinaryName(tc.name, tc.version, tc.goos); got != tc.want {
			t.Errorf("versionedBinaryName(%q, %q, %q) = %q, want %q",
				tc.name, tc.version, tc.goos, got, tc.want)
		}
	}
}

func TestWriteBinaryAtomicReplacesSymlinkWithoutWritingThrough(t *testing.T) {
	binDir := t.TempDir()
	versioned := filepath.Join(binDir, "nocalc-v0.1.5")
	if err := os.WriteFile(versioned, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	stable := filepath.Join(binDir, "nocalc")
	if err := os.Symlink(versioned, stable); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	if err := writeBinaryAtomic(binDir, "nocalc", []byte("local-build")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(stable)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "local-build" {
		t.Fatalf("stable entry = %q, want local-build", got)
	}
	if fi, err := os.Lstat(stable); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("stable entry should be a regular file, Lstat = %v, err = %v", fi, err)
	}
	kept, err := os.ReadFile(versioned)
	if err != nil {
		t.Fatal(err)
	}
	if string(kept) != "v1" {
		t.Fatalf("versioned binary was written through: %q", kept)
	}
}

func TestReplaceBinSymlinkRepointsAndIsIdempotent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privileges on Windows")
	}
	binDir := t.TempDir()
	for _, name := range []string{"nocalc-v0.1.4", "nocalc-v0.1.5"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(name), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	link := filepath.Join(binDir, "nocalc")
	assertTarget := func(want string) {
		t.Helper()
		fi, err := os.Lstat(link)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			t.Fatal("stable entry is not a symlink")
		}
		got, err := os.Readlink(link)
		if err != nil {
			t.Fatal(err)
		}
		wantPath := filepath.Join(binDir, want)
		if got != wantPath {
			t.Fatalf("symlink target = %q, want %q", got, wantPath)
		}
	}

	if err := replaceBinSymlink(binDir, "nocalc", "nocalc-v0.1.4"); err != nil {
		t.Fatal(err)
	}
	assertTarget("nocalc-v0.1.4")

	if err := replaceBinSymlink(binDir, "nocalc", "nocalc-v0.1.5"); err != nil {
		t.Fatal(err)
	}
	assertTarget("nocalc-v0.1.5")

	// 同一目標重複安裝不應報錯，且仍指向同一版本。
	if err := replaceBinSymlink(binDir, "nocalc", "nocalc-v0.1.5"); err != nil {
		t.Fatal(err)
	}
	assertTarget("nocalc-v0.1.5")

	// 舊布局的實體檔也要能被軟鏈接取代。
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("plain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := replaceBinSymlink(binDir, "nocalc", "nocalc-v0.1.4"); err != nil {
		t.Fatal(err)
	}
	assertTarget("nocalc-v0.1.4")
}
