package lsp

import "strings"

// SignatureHelpProvider implements the textDocument/signatureHelp feature.
// It uses SymbolIndex to find function definitions and return parameter information.
type SignatureHelpProvider struct {
	index *SymbolIndex
	doc   *TextDocument
}

func NewSignatureHelpProvider(doc *TextDocument, index *SymbolIndex) *SignatureHelpProvider {
	return &SignatureHelpProvider{
		index: index,
		doc:   doc,
	}
}

// textBeforePosition returns the document text up to (not including) position.
func textBeforePosition(text string, position Position) string {
	lines := getLines(text)
	line := int(position.Line)
	if line >= len(lines) {
		line = len(lines) - 1
	}
	if line < 0 {
		return ""
	}
	var b strings.Builder
	for i := 0; i < line; i++ {
		b.WriteString(lines[i])
		b.WriteByte('\n')
	}
	cur := lines[line]
	col := int(position.Character)
	if col > len(cur) {
		col = len(cur)
	}
	if col < 0 {
		col = 0
	}
	b.WriteString(cur[:col])
	return b.String()
}

// findCallContext scans backwards from the end of text to find the innermost
// unclosed `(` and the identifier immediately before it. It also counts the
// top-level commas after that `(` so the caller can report the active parameter.
func findCallContext(before string) (name string, active int, ok bool) {
	depth := 0
	open := -1
	for i := len(before) - 1; i >= 0; i-- {
		c := before[i]
		switch c {
		case ')':
			depth++
		case '(':
			if depth == 0 {
				open = i
			} else {
				depth--
			}
		case '\n', ';', '{', '}':
			if depth == 0 {
				return "", 0, false
			}
		}
		if open >= 0 {
			break
		}
	}
	if open < 0 {
		return "", 0, false
	}

	// Identifier directly before `(` (whitespace allowed in between).
	j := open - 1
	for j >= 0 && (before[j] == ' ' || before[j] == '\t') {
		j--
	}
	end := j
	for j >= 0 {
		c := before[j]
		isWord := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
		if !isWord {
			break
		}
		j--
	}
	if j == end {
		return "", 0, false
	}
	name = before[j+1 : end+1]

	// Count commas between the open paren and the cursor at nesting level 0.
	active = 0
	d := 0
	for k := open + 1; k < len(before); k++ {
		switch before[k] {
		case '(', '[', '{':
			d++
		case ')', ']', '}':
			if d > 0 {
				d--
			}
		case ',':
			if d == 0 {
				active++
			}
		}
	}
	return name, active, true
}

// GetSignatureHelp returns signature information for the function call at the given position.
func (sp *SignatureHelpProvider) GetSignatureHelp(position Position) (*SignatureHelp, bool) {
	if sp.doc == nil || sp.index == nil {
		return nil, false
	}

	word := ""
	active := 0
	before := textBeforePosition(sp.doc.Text, position)
	if name, act, ok := findCallContext(before); ok {
		word = name
		active = act
	} else {
		word = getWordBeforePosition(sp.doc.Text, position)
	}
	if word == "" {
		return nil, false
	}

	entry, ok := sp.index.Lookup(word)
	if !ok {
		return nil, false
	}

	if len(entry.Params) == 0 {
		return nil, false
	}
	if active >= len(entry.Params) {
		active = len(entry.Params) - 1
	}
	if active < 0 {
		active = 0
	}

	var paramsInfo []ParameterInformation
	for _, p := range entry.Params {
		label := p.Name
		if p.Type != "" {
			label += " " + p.Type
		}
		paramsInfo = append(paramsInfo, ParameterInformation{
			Label: label,
		})
	}

	return &SignatureHelp{
		Signatures: []SignatureInformation{
			{
				Label:      entry.Type,
				Parameters: paramsInfo,
			},
		},
		ActiveSignature: 0,
		ActiveParameter: active,
	}, true
}
