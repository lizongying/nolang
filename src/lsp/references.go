package lsp

import "fmt"

type ReferencesProvider struct {
	index *SymbolIndex
	doc   *TextDocument
}

func NewReferencesProvider(doc *TextDocument, index *SymbolIndex) *ReferencesProvider {
	return &ReferencesProvider{
		index: index,
		doc:   doc,
	}
}

func (rp *ReferencesProvider) GetReferences(position Position, includeDeclaration bool) []Location {
	word := getWordAtPosition(rp.doc.Text, position)
	if word == "" {
		return []Location{}
	}

	if rp.index == nil {
		return []Location{}
	}

	refs := rp.index.GetReferences(word)

	// Drop duplicate locations (the walker can record the same reference twice)
	// and references from other files for includeDeclaration dedupe.
	dedup := make([]Location, 0, len(refs))
	seen := make(map[string]bool, len(refs))
	appendLoc := func(loc Location) {
		key := fmt.Sprintf("%s|%d:%d-%d:%d", loc.URI, loc.Range.Start.Line, loc.Range.Start.Character, loc.Range.End.Line, loc.Range.End.Character)
		if seen[key] {
			return
		}
		seen[key] = true
		dedup = append(dedup, loc)
	}
	for _, r := range refs {
		appendLoc(r)
	}

	if includeDeclaration {
		entry, ok := rp.index.GetDefinition(word)
		if ok {
			appendLoc(entry.Location)
		}
	}

	return dedup
}

type ReferenceParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
	Position     Position               `json:"position"`
	Context      ReferenceContext       `json:"context"`
}

type ReferenceContext struct {
	IncludeDeclaration bool `json:"includeDeclaration"`
}

func NewReferenceParams(textDocument TextDocumentIdentifier, position Position, includeDeclaration bool) ReferenceParams {
	return ReferenceParams{
		TextDocument: textDocument,
		Position:     position,
		Context: ReferenceContext{
			IncludeDeclaration: includeDeclaration,
		},
	}
}
