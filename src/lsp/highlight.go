package lsp

import "fmt"

// DocumentHighlightProvider implements the textDocument/documentHighlight feature.
// It uses SymbolIndex to find all references and the definition of a symbol,
// and returns their ranges with highlight kinds.
type DocumentHighlightProvider struct {
	index *SymbolIndex
	doc   *TextDocument
}

func NewDocumentHighlightProvider(doc *TextDocument, index *SymbolIndex) *DocumentHighlightProvider {
	return &DocumentHighlightProvider{
		index: index,
		doc:   doc,
	}
}

// GetHighlights returns document highlights for the symbol at the given position.
// References are marked as DocumentHighlightKindText, and the definition is marked as Write.
func (dp *DocumentHighlightProvider) GetHighlights(position Position) []DocumentHighlight {
	word := getWordAtPosition(dp.doc.Text, position)
	if word == "" {
		return []DocumentHighlight{}
	}

	if dp.index == nil {
		return []DocumentHighlight{}
	}

	refs := dp.index.GetReferences(word)
	var highlights []DocumentHighlight
	seen := make(map[string]bool)
	docURI := ""
	if dp.doc != nil {
		docURI = dp.doc.Item.URI
	}
	for _, ref := range refs {
		if ref.URI != docURI {
			continue
		}
		key := fmt.Sprintf("%d:%d-%d:%d", ref.Range.Start.Line, ref.Range.Start.Character, ref.Range.End.Line, ref.Range.End.Character)
		if seen[key] {
			continue
		}
		seen[key] = true
		highlights = append(highlights, DocumentHighlight{
			Range: ref.Range,
			Kind:  DocumentHighlightKindText,
		})
	}

	def, ok := dp.index.GetDefinition(word)
	if ok && def.Location.URI == docURI {
		key := fmt.Sprintf("%d:%d-%d:%d", def.Location.Range.Start.Line, def.Location.Range.Start.Character, def.Location.Range.End.Line, def.Location.Range.End.Character)
		if !seen[key] {
			seen[key] = true
			highlights = append(highlights, DocumentHighlight{
				Range: def.Location.Range,
				Kind:  DocumentHighlightKindWrite,
			})
		}
	}

	return highlights
}
