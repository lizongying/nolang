package parser

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
)

func parseRetainsProbe(t *testing.T, src string) (*Program, []string) {
	t.Helper()
	p := New(lexer.New(src))
	p.Filename = "retains.no"
	prog := p.ParseProgram()
	return prog, p.Errors()
}

func TestExternRetainsAnnotation(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		want    []string
		wantErr string
	}{
		{
			name: "single-quoted",
			src:  "#{native}\n\n#{c, retains='p'}\n_send = (p *byte, n i64) (r i64)\n",
			want: []string{"p"},
		},
		{
			name: "list",
			src:  "#{native}\n\n#{c, retains=['p', 'q']}\n_send = (p *byte, q *byte) (r i64)\n",
			want: []string{"p", "q"},
		},
		{
			name: "no-retains",
			src:  "#{native}\n\n#{c}\n_send = (p *byte) (r i64)\n",
			want: nil,
		},
		{
			name:    "unknown-parameter",
			src:     "#{native}\n\n#{c, retains='missing'}\n_send = (p *byte) (r i64)\n",
			wantErr: "e7kwv43t",
		},
		{
			name:    "missing-value",
			src:     "#{native}\n\n#{c, retains}\n_send = (p *byte) (r i64)\n",
			wantErr: "7q5oybzm",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prog, errs := parseRetainsProbe(t, tc.src)
			if tc.wantErr != "" {
				for _, e := range errs {
					if strings.Contains(e, tc.wantErr) {
						return
					}
				}
				t.Fatalf("expected %s error, got %v", tc.wantErr, errs)
			}
			if len(errs) > 0 {
				t.Fatalf("unexpected parse errors: %v", errs)
			}
			var es *ExternStatement
			for _, st := range prog.Statements {
				if x, ok := st.(*ExternStatement); ok {
					es = x
					break
				}
			}
			if es == nil {
				t.Fatal("no ExternStatement parsed")
			}
			if !reflect.DeepEqual(es.Retains, tc.want) {
				t.Fatalf("Retains = %v, want %v", es.Retains, tc.want)
			}
			for _, r := range tc.want {
				if !es.RetainsParam(r) {
					t.Errorf("RetainsParam(%q) = false", r)
				}
			}
			if es.RetainsParam("not-a-param") {
				t.Error("RetainsParam(unknown) = true")
			}
		})
	}
}
