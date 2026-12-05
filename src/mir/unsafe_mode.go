package mir

import "sync/atomic"

// noBoundsCheck holds the `-unsafe` switch: when set, indexing does not emit
// the runtime range comparisons that make an out-of-range subscript yield
// `err(code.index-out)` instead of reading / writing past the container.
//
// WHY THIS IS A PACKAGE GLOBAL (and not a Module field): the checks are decided
// in TWO different places that do not share a context — hir2mir lowers `x ?= v[i]`
// into an explicit idx/len comparison (`lowerSafeIndexAt`, `lowerSafeUTF8Index`,
// `lowerGrowWriteIndex`), while codegen emits the store-growth guard
// (`emitIndexStore` -> `ensureVecBuffer`). Threading a flag through both would
// mean a new parameter on LowerHIR, on EmitLLVM, and on every helper between
// them, for a switch that is per-BUILD and never per-module. This mirrors
// mirTarget / emitTriple, which are declared here for the same reason.
//
// LIFETIME: the build driver sets it once per Compile from BuildOptions, before
// LowerHIR runs. A process that builds several modules in sequence must reset it
// between builds — build.Transpiler does that on every SetNoBoundsCheck call,
// including the `false` default.
var noBoundsCheck atomic.Bool

// SetNoBoundsCheck arms or disarms the `-unsafe` bounds-check elision for every
// subsequent lowering and codegen call in this process.
//
// The elision is deliberately NARROW — it removes the range comparisons, not
// memory safety for a container that was never allocated:
//
//   - Safe subscript (`x ?= v[i]`, `#{index-out=...}`) stops comparing the index
//     against the length, so it always takes the in-bounds arm. An out-of-range
//     read therefore returns whatever is at that address (or faults) instead of
//     `err('index out of range', code.index-out)`.
//   - A `%vec` element write stops growing the buffer to cover the index. The
//     null-data allocation is KEPT: a `%vec` whose data pointer is 0 has no
//     storage at all, so writing through it is a guaranteed fault with no
//     upside — that is a missing allocation, not a bounds check.
//
// Everything else is untouched: integer overflow still returns `err` unless the
// declaration says `#{overflow=wrap}`, ownership / drop points are unchanged,
// and `?T` payloads keep their tag discipline. `-unsafe` is a performance escape
// hatch for code whose indices are already proven, never a general "off" switch.
func SetNoBoundsCheck(skip bool) {
	noBoundsCheck.Store(skip)
}

// NoBoundsCheck reports whether the `-unsafe` elision is currently armed. Used
// by lowering and codegen; exported so tests can assert the plumbing without
// reaching into the atomic.
func NoBoundsCheck() bool { return noBoundsCheck.Load() }
