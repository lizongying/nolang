package parser

// process_ep_internal_test.go — pr-step 哨兵必须能随 AST 磁盘缓存的 gob 往返，
// 否则缓存命中时（不再跑 expandProcessSpawns）pr 步骤会退化成 `awy` 组里的
// 屏障，co/th 又被串行化。

import (
	"bytes"
	"encoding/gob"
	"testing"

	"github.com/lizongying/nolang/lexer"
)

func TestPrStepMarkersSurviveGobRoundTrip(t *testing.T) {
	src := `w = (v i64) {
}
t = () {
    awy {
        pr w(1)
        pr {
            x = 2
        }
    }
}
`
	p := New(lexer.NewCached("prstep.no", src))
	orig := p.ParseProgram()
	if orig == nil || len(p.Errors()) > 0 {
		t.Fatalf("parse failed: %v", p.Errors())
	}
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(&CachedProgram{Prog: orig}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	var dec CachedProgram
	if err := gob.NewDecoder(&buf).Decode(&dec); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if dec.Prog == nil {
		t.Fatal("decoded program is nil")
	}

	// 在解码后的函数体里找到 awy 组。
	var group *BlockStatement
	for _, st := range dec.Prog.Statements {
		fd, ok := st.(*FunctionDefinition)
		if !ok || fd.Name != "t" || fd.Body == nil {
			continue
		}
		for _, b := range fd.Body.Statements {
			if bs, ok := b.(*BlockStatement); ok && bs.IsAwaitGroup {
				group = bs
			}
		}
	}
	if group == nil {
		t.Fatal("no awy group in decoded t")
	}
	markedLets, markedExprs, unmarkedTail := 0, 0, 0
	for _, st := range group.Statements {
		switch s := st.(type) {
		case *LetStatement:
			if s.ItArmType == prStepLetMarker {
				markedLets++
			}
			if s.Name != nil && len(s.Name.Value) >= len("__acworst") &&
				s.Name.Value[:len("__acworst")] == "__acworst" {
				if s.ItArmType != "" {
					t.Fatalf("group tail let must stay unmarked, got ItArmType=%q", s.ItArmType)
				}
				unmarkedTail++
			}
		case *ExpressionStatement:
			if s.TimeoutMs == prStepExprTimeout {
				markedExprs++
			} else if sm, ok := s.Expression.(*SurfaceMatch); ok {
				// 组尾汇报臂不带 pr-step 标记。
				if len(sm.Arms) == 1 {
					if cond, ok := sm.Arms[0].Condition.(*InfixExpression); ok && cond.Operator == "!=" {
						if s.TimeoutMs != 0 {
							t.Fatalf("group tail report must stay unmarked, got TimeoutMs=%d", s.TimeoutMs)
						}
					}
				}
			}
		}
	}
	if markedLets == 0 {
		t.Fatal("no pr-step let markers survived the gob round-trip")
	}
	if markedExprs == 0 {
		t.Fatal("no pr-step expression markers survived the gob round-trip")
	}
	if unmarkedTail != 1 {
		t.Fatalf("group tail lets = %d, want 1 unmarked __acworst", unmarkedTail)
	}
}
