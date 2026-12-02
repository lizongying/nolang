package build

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestVetFileWithLintsParallelUnionAliases guards the directory-vet race that
// made CI job 143298662273 fail: checker validation state (notably the union
// alias table used by 6fgg3htw) is rebuilt per program in package-level
// variables. When two files were vetted concurrently, one file could read the
// other file's alias table and report spurious argument-type errors for its own
// local union alias. VetFileWithLints now serializes whole compilations.
func TestVetFileWithLintsParallelUnionAliases(t *testing.T) {
	dir := t.TempDir()
	sources := map[string]string{
		"a.no": "num-a = i32 | i64\nf = (x num-a) { print(x) }\nf(1)\n",
		"b.no": "num-b = i32 | i64\ng = (x num-b) { print(x) }\ng(1)\n",
	}
	paths := make([]string, 0, len(sources))
	for name, src := range sources {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(src), 0644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		paths = append(paths, p)
	}

	// Two rounds are enough to interleave both files; each vet compile parses
	// the whole std surface, so keep the loop small for the normal test suite.
	for round := 0; round < 2; round++ {
		var wg sync.WaitGroup
		errs := make(chan string, len(paths)*2)
		for _, p := range paths {
			wg.Add(1)
			go func(p string) {
				defer wg.Done()
				lints, err := VetFileWithLints(p, BuildOptions{})
				if err != nil {
					errs <- filepath.Base(p) + ": " + err.Error()
					return
				}
				for _, l := range lints {
					if l.TraceID == "6fgg3htw" || strings.Contains(l.Message, "expected 'num-") {
						errs <- filepath.Base(p) + ": " + l.Message
					}
				}
			}(p)
		}
		wg.Wait()
		close(errs)
		for e := range errs {
			t.Errorf("round %d: spurious union-argument diagnostic: %s", round, e)
		}
	}
}
