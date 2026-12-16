#!/usr/bin/env bash
# compiler_eval.sh — SHS vs Go 编译器评价体系入口（薄 wrapper）
# 规格：.agents/specs/shs-go-compiler-eval.md
# 实际采集逻辑在 scripts/compiler_eval.py；本脚本只固定工具链 PATH 并转交参数。
set -u
cd /Users/lizongying/IdeaProjects/no || exit 2
export PATH="/opt/homebrew/bin:/opt/homebrew/opt/llvm/bin:$PATH"
exec python3 scripts/compiler_eval.py "$@"
