package api

import (
	"errors"
	"fmt"
)

// MaxTextEdits bounds the edits of one PATCH /api/v1/content request
// (docs/SPEC-edits.md), so that a request cannot multiply the work done on
// a file that is already held in memory.
const MaxTextEdits = 64

// TextEdit replaces exact text. Without ReplaceAll, OldText must occur
// exactly once in the content it is applied to; the match is byte for byte,
// so line endings and whitespace are significant.
type TextEdit struct {
	OldText    string `json:"old_text"`
	NewText    string `json:"new_text"`
	ReplaceAll bool   `json:"replace_all,omitempty"`
}

// TextEditRequest is the body of PATCH /api/v1/content/{path}. Edits are
// applied in order, each to the result of the previous ones, and either all
// of them are stored or none.
type TextEditRequest struct {
	Edits []TextEdit `json:"edits"`
}

// Validate checks the request shape without looking at any content.
func (r TextEditRequest) Validate() error {
	switch {
	case len(r.Edits) == 0:
		return errors.New("at least one edit is required")
	case len(r.Edits) > MaxTextEdits:
		return fmt.Errorf("at most %d edits are allowed per request, got %d", MaxTextEdits, len(r.Edits))
	}
	for i, e := range r.Edits {
		if e.OldText == "" {
			return fmt.Errorf("edit %d: old_text must not be empty", i)
		}
		// An edit that changes nothing is almost always a mistake in the
		// caller's copy of the text, so it is reported instead of silently
		// succeeding.
		if e.OldText == e.NewText {
			return fmt.Errorf("edit %d: old_text and new_text are equal", i)
		}
	}
	return nil
}

// TextEditResult describes what one edit changed. StartLine and EndLine
// (1-based, inclusive) delimit the lines of the final content that the
// edit's replacements occupy.
type TextEditResult struct {
	Replacements int `json:"replacements"`
	StartLine    int `json:"start_line"`
	EndLine      int `json:"end_line"`
}

// TextEditResponse is the response of PATCH /api/v1/content/{path}.
// Changed is false when the edits cancel out: nothing is stored and the
// revision stays the same.
type TextEditResponse struct {
	Object  Object           `json:"object"`
	Changed bool             `json:"changed"`
	Edits   []TextEditResult `json:"edits"`
}
