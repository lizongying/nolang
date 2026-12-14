package checker

import "testing"

//  Regression for the nohub build-index crash (2026-12-14).
//
//  `args` is a std module namespace (args.count(), args.get(), ...), not a
//  []str value. Passing the namespace itself where a []str parameter is
//  expected used to slip through the checker: resolveExprType returned ""
//  for the bare identifier, so the type-compat guard skipped the argument.
//  Codegen then lowered the module descriptor as a vector header; len()
//  read 0x42000000 and the program segfaulted on the first index.
//
//  The checker must reject module identifiers used as values, while keeping
//  module-qualified calls and os.args() legal.

func TestModuleIdentifierRejectedAsSliceArgument(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "args_namespace",
			src: `take = (xs []str) {
    print(xs.len())
}

take(args)`,
		},
		{
			name: "os_namespace",
			src: `take = (xs []str) {
    print(xs.len())
}

take(os)`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			results := ValidateFuncArgs(parseProg(t, c.src), "")
			if n := countTrace(results, "6fgg3htw"); n == 0 {
				t.Fatalf("module identifier passed as []str must be rejected, got 0; all: %v", results)
			}
		})
	}
}

func TestModuleIdentifierAsValueLegalShapes(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "module_call_still_legal",
			src: `n = args.count()
print(n)`,
		},
		{
			name: "os_args_slice_still_legal",
			src: `take = (xs []str) {
    print(xs.len())
}

take(os.args())`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			results := ValidateFuncArgs(parseProg(t, c.src), "")
			if n := countTrace(results, "6fgg3htw"); n != 0 {
				t.Fatalf("legal module usage must not be rejected, got %d 6fgg3htw; all: %v", n, results)
			}
		})
	}
}
