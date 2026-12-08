package service

import (
	"bytes"
	"unicode/utf8"

	"go.xchunk.org/vela/api"
)

// maxReportedMatches bounds the line numbers listed for an ambiguous edit.
const maxReportedMatches = 20

// isEditableText reports whether content can be edited as text: valid UTF-8
// without NUL bytes, which is what "vela edit" accepts too.
func isEditableText(b []byte) bool {
	return utf8.Valid(b) && bytes.IndexByte(b, 0) < 0
}

// span is a byte range [start, end) of the content being edited.
type span struct{ start, end int }

// applyEdits applies edits in order, each to the result of the previous
// ones (docs/SPEC-edits.md §2.2). It returns the new content and, per edit,
// the lines of the final content its replacements occupy. The first edit
// that does not match exactly once (or at all, with ReplaceAll) fails the
// whole call with ErrEditNotFound or ErrEditAmbiguous.
func applyEdits(src []byte, edits []api.TextEdit) ([]byte, []api.TextEditResult, error) {
	cur := src
	spans := make([]span, 0, len(edits))
	counts := make([]int, 0, len(edits))
	for i, e := range edits {
		old := []byte(e.OldText)
		matches := findAll(cur, old)
		switch {
		case len(matches) == 0:
			return nil, nil, newErr(ErrEditNotFound, map[string]any{"edit_index": i},
				"edit %d: old_text was not found; it must match the current content exactly, including whitespace and line endings", i)
		case len(matches) > 1 && !e.ReplaceAll:
			lines := make([]int, 0, min(len(matches), maxReportedMatches))
			for _, m := range matches[:cap(lines)] {
				lines = append(lines, lineAt(cur, m))
			}
			return nil, nil, newErr(ErrEditAmbiguous, map[string]any{"edit_index": i, "matches": len(matches), "lines": lines},
				"edit %d: old_text occurs %d times; add surrounding text to make it unique or set replace_all", i, len(matches))
		}
		next, mapPos := replaceAt(cur, matches, len(old), []byte(e.NewText))
		// Earlier ranges move with the text around them and widen when this
		// edit replaces part of them.
		for j := range spans {
			spans[j] = span{mapPos(spans[j].start, false), mapPos(spans[j].end, true)}
		}
		last := matches[len(matches)-1]
		spans = append(spans, span{matches[0], mapPos(last+len(old), true)})
		counts = append(counts, len(matches))
		cur = next
	}
	results := make([]api.TextEditResult, len(spans))
	for i, s := range spans {
		start := lineAt(cur, s.start)
		end := start
		if s.end > s.start {
			end = lineAt(cur, s.end-1)
		}
		results[i] = api.TextEditResult{Replacements: counts[i], StartLine: start, EndLine: end}
	}
	return cur, results, nil
}

// findAll returns the offsets of the non-overlapping occurrences of sub in
// b, from left to right.
func findAll(b, sub []byte) []int {
	var out []int
	for off := 0; ; {
		i := bytes.Index(b[off:], sub)
		if i < 0 {
			return out
		}
		out = append(out, off+i)
		off += i + len(sub)
	}
}

// replaceAt replaces oldLen bytes at each of the sorted, non-overlapping
// offsets with repl. The returned function maps an offset of b to the new
// content: an offset inside a replaced range moves to the start of its
// replacement, or to its end when the offset ends a range (isEnd), so that
// a range touching the replacement grows to include it.
func replaceAt(b []byte, at []int, oldLen int, repl []byte) ([]byte, func(int, bool) int) {
	var buf bytes.Buffer
	buf.Grow(len(b) + len(at)*(len(repl)-oldLen))
	prev := 0
	for _, a := range at {
		buf.Write(b[prev:a])
		buf.Write(repl)
		prev = a + oldLen
	}
	buf.Write(b[prev:])
	grow := len(repl) - oldLen
	mapPos := func(x int, isEnd bool) int {
		delta := 0
		for _, a := range at {
			switch {
			case x <= a:
				return x + delta
			case x < a+oldLen:
				if isEnd {
					return a + delta + len(repl)
				}
				return a + delta
			}
			delta += grow
		}
		return x + delta
	}
	return buf.Bytes(), mapPos
}

// lineAt returns the 1-based line number of offset off in b.
func lineAt(b []byte, off int) int {
	return 1 + bytes.Count(b[:off], []byte{'\n'})
}
