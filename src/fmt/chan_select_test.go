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

const selectSingleCanonical = `i <- URLS: {
    i: {
        ok -> print(it)

        nil -> _

        err -> _
    }
}
`

const selectSugarCanonical = `<- URLS | URLS2: {
    URLS -> print('a')

    -> _
}
`

// Two-layer form: the first level picks the ready channel, the second level
// matches the receive status (ok / nil / err). The nested status arms follow
// the normal match-arm rule of one blank line between arms.
const selectTwoLayerCanonical = `i <- URLS | URLS2 | URLS3: {
    URLS -> {
        ok -> print('URLS: {it}')

        nil -> print('URLS closed')

        err -> print('URLS error')
    }

    URLS2 -> {
        ok -> print('URLS2: {i}')

        nil -> _

        err -> _
    }

    -> _
}
`

func TestFormatSelectRoundTrip(t *testing.T) {
	for _, src := range []string{selectBareCanonical, selectSingleCanonical, selectSugarCanonical, selectTwoLayerCanonical} {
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
