package fmt

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

const selectBareCanonical = `i <- URLS | URLS2 | URLS3: {
    URLS -> {
        v ?str = it.try-recv()
        v: {
            ok -> print('URLS got {it}')

            -> _
        }
    }

    URLS2 -> {
        v ?str = it.try-recv()
        v: {
            ok -> print('URLS2 got {it}')

            -> _
        }
    }

    -> print('other')
}
`

const selectExplicitCanonical = `select i <- URLS | URLS2 | URLS3: {
    i: {
        URLS -> {
            v ?str = it.try-recv()
            v: {
                ok -> print('URLS got {it}')

                -> _
            }
        }

        URLS2 -> {
            v ?str = it.try-recv()
            v: {
                ok -> print('URLS2 got {it}')

                -> _
            }
        }

        -> print('other')
    }
}
`

const selectSugarCanonical = `<- URLS | URLS2: {
    URLS -> print('a')

    -> _
}
`

func TestFormatSelectRoundTrip(t *testing.T) {
	for _, src := range []string{selectBareCanonical, selectExplicitCanonical, selectSugarCanonical} {
		l := lexer.New(src)
		p := parser.New(l)
		p.SkipLowering = true
		prog := p.ParseProgram()
		if errs := p.Errors(); len(errs) > 0 {
			t.Fatalf("parse errors for %q: %v", src, errs)
		}
		out := FormatProgram(prog, src)
		if out != src {
			t.Fatalf("select did not round-trip:\n--- got ---\n%s\n--- want ---\n%s", out, src)
		}
		if again := FormatFile(out); again != out {
			t.Fatalf("select formatting is not idempotent:\n%s", again)
		}
	}
}
