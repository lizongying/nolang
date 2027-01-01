package hir

// HIRVersion is the version of the HIR *shape*: everything that runs after
// ParseProgram — H0 sugar elimination, the match representation, union/slice/
// generic monomorphisation, assembly renaming and module prefixing, clone
// isolation.
//
// Documentation only: there is no HIR disk cache today, so nothing reads this
// at runtime. Its former counterpart parser.ASTVersion was retired on
// 2026-12-31 — the hand-written bump discipline it enforced is now covered
// structurally by parser.SrcSigKey (the build-time whole-source content hash
// folded into every AST cache key). If an HIR disk cache is ever added, its
// key must likewise fold in a content hash rather than a hand-written version
// string; until then this constant is a documentation anchor, not a
// correctness mechanism.
//
// The point of the old AST/HIR split remains valid and is worth restating:
// an HIR-only change must not throw away the AST cache — the AST of an
// unchanged source file is still the AST of that source file, no matter how
// the lowering passes were reshaped.
//
// Informal bump rule (nothing enforces it): any change that alters the HIR
// tree produced from an unchanged AST. Not required for MIR/LLVM changes
// (those are downstream of HIR).
const HIRVersion = "2026-12-31.1"
