package lexer

import "testing"

// `??` must be a distinct token, appended after the PR anchor so existing
// iota numbers (and self-hosted tok.no) stay unchanged.
func TestLexerQuestionQuestion(t *testing.T) {
	input := "a = f() ? 0\nb = f() ?? 0\nc ?= f()\n"
	lex := New(input)
	var got []TokenType
	for {
		tok := lex.NextToken()
		if tok.Type == EOF {
			break
		}
		if tok.Type == NEWLINE {
			continue
		}
		got = append(got, tok.Type)
	}
	want := []TokenType{
		IDENT, ASSIGN, IDENT, LPAREN, RPAREN, QUESTION, INT,
		IDENT, ASSIGN, IDENT, LPAREN, RPAREN, QUESTION_QUESTION, INT,
		IDENT, QUESTION_ASSIGN, IDENT, LPAREN, RPAREN,
	}
	if len(got) != len(want) {
		t.Fatalf("token count %d, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("token[%d] = %v, want %v", i, got[i], want[i])
		}
	}
	if tokenNames[QUESTION_QUESTION] != "QUESTION_QUESTION(??)" {
		t.Fatalf("tokenNames[QUESTION_QUESTION] = %q", tokenNames[QUESTION_QUESTION])
	}
}
