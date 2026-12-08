package service

import (
	"errors"
	"reflect"
	"testing"

	"go.xchunk.org/vela/api"
)

func TestApplyEdits(t *testing.T) {
	t.Parallel()
	type res = api.TextEditResult
	tests := []struct {
		name  string
		src   string
		edits []api.TextEdit
		want  string
		lines []res
	}{
		{
			name:  "single line",
			src:   "a\n- [ ] deploy\nc\n",
			edits: []api.TextEdit{{OldText: "- [ ] deploy", NewText: "- [x] deploy"}},
			want:  "a\n- [x] deploy\nc\n",
			lines: []res{{Replacements: 1, StartLine: 2, EndLine: 2}},
		},
		{
			name: "edits apply in order",
			src:  "one\ntwo\n",
			edits: []api.TextEdit{
				{OldText: "one", NewText: "uno"},
				{OldText: "uno\ntwo", NewText: "uno\ndos"},
			},
			want: "uno\ndos\n",
			// The second edit overlaps the first, whose range widens to
			// cover it.
			lines: []res{{Replacements: 1, StartLine: 1, EndLine: 2}, {Replacements: 1, StartLine: 1, EndLine: 2}},
		},
		{
			name:  "replace all",
			src:   "v1 x\nv1\ny v1\n",
			edits: []api.TextEdit{{OldText: "v1", NewText: "v2", ReplaceAll: true}},
			want:  "v2 x\nv2\ny v2\n",
			lines: []res{{Replacements: 3, StartLine: 1, EndLine: 3}},
		},
		{
			name:  "deletion of whole lines",
			src:   "a\nb\nc\n",
			edits: []api.TextEdit{{OldText: "b\n", NewText: ""}},
			want:  "a\nc\n",
			lines: []res{{Replacements: 1, StartLine: 2, EndLine: 2}},
		},
		{
			name: "later insertion shifts an earlier range",
			src:  "head\nmid\ntail\n",
			edits: []api.TextEdit{
				{OldText: "tail", NewText: "TAIL"},
				{OldText: "head\n", NewText: "head\nnew 1\nnew 2\n"},
			},
			want:  "head\nnew 1\nnew 2\nmid\nTAIL\n",
			lines: []res{{Replacements: 1, StartLine: 5, EndLine: 5}, {Replacements: 1, StartLine: 1, EndLine: 3}},
		},
		{
			name: "later edit inside an earlier range widens it",
			src:  "x\n",
			edits: []api.TextEdit{
				{OldText: "x", NewText: "a\nb\nc"},
				{OldText: "b", NewText: "B1\nB2"},
			},
			want:  "a\nB1\nB2\nc\n",
			lines: []res{{Replacements: 1, StartLine: 1, EndLine: 4}, {Replacements: 1, StartLine: 2, EndLine: 3}},
		},
		{
			name:  "last line without newline",
			src:   "a\nend",
			edits: []api.TextEdit{{OldText: "end", NewText: "fin"}},
			want:  "a\nfin",
			lines: []res{{Replacements: 1, StartLine: 2, EndLine: 2}},
		},
		{
			name:  "insertion after an anchor",
			src:   "[a]\nk=1\n",
			edits: []api.TextEdit{{OldText: "[a]\n", NewText: "[a]\nk=0\n"}},
			want:  "[a]\nk=0\nk=1\n",
			lines: []res{{Replacements: 1, StartLine: 1, EndLine: 2}},
		},
		{
			name:  "CRLF matches exactly",
			src:   "a\r\nb\r\n",
			edits: []api.TextEdit{{OldText: "a\r\nb", NewText: "A\r\nB"}},
			want:  "A\r\nB\r\n",
			lines: []res{{Replacements: 1, StartLine: 1, EndLine: 2}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, results, err := applyEdits([]byte(tt.src), tt.edits)
			if err != nil {
				t.Fatalf("applyEdits() error = %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("content = %q; want %q", got, tt.want)
			}
			if !reflect.DeepEqual(results, tt.lines) {
				t.Errorf("results = %+v; want %+v", results, tt.lines)
			}
		})
	}
}

func TestApplyEditsErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		src     string
		edits   []api.TextEdit
		kind    error
		details map[string]any
	}{
		{
			name:    "not found",
			src:     "a\nb\n",
			edits:   []api.TextEdit{{OldText: "a", NewText: "A"}, {OldText: "zzz", NewText: "y"}},
			kind:    ErrEditNotFound,
			details: map[string]any{"edit_index": 1},
		},
		{
			name:    "LF does not match CRLF",
			src:     "a\r\nb\r\n",
			edits:   []api.TextEdit{{OldText: "a\nb", NewText: "x"}},
			kind:    ErrEditNotFound,
			details: map[string]any{"edit_index": 0},
		},
		{
			name:    "ambiguous",
			src:     "x\ny\nx\nx\n",
			edits:   []api.TextEdit{{OldText: "x", NewText: "z"}},
			kind:    ErrEditAmbiguous,
			details: map[string]any{"edit_index": 0, "matches": 3, "lines": []int{1, 3, 4}},
		},
		{
			name:    "ambiguity is judged after earlier edits",
			src:     "a b\n",
			edits:   []api.TextEdit{{OldText: "b", NewText: "a"}, {OldText: "a", NewText: "c"}},
			kind:    ErrEditAmbiguous,
			details: map[string]any{"edit_index": 1, "matches": 2, "lines": []int{1, 1}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := applyEdits([]byte(tt.src), tt.edits)
			var se *Error
			if !errors.Is(err, tt.kind) || !errors.As(err, &se) {
				t.Fatalf("applyEdits() error = %v; want kind %v", err, tt.kind)
			}
			if !reflect.DeepEqual(se.Details, tt.details) {
				t.Errorf("details = %#v; want %#v", se.Details, tt.details)
			}
		})
	}
}

func TestAmbiguousLinesAreCapped(t *testing.T) {
	t.Parallel()
	src := make([]byte, 0, 60)
	for range 30 {
		src = append(src, "x\n"...)
	}
	_, _, err := applyEdits(src, []api.TextEdit{{OldText: "x", NewText: "y"}})
	var se *Error
	if !errors.As(err, &se) {
		t.Fatalf("applyEdits() error = %v", err)
	}
	if se.Details["matches"] != 30 || len(se.Details["lines"].([]int)) != maxReportedMatches {
		t.Errorf("details = %v; want 30 matches and %d lines", se.Details, maxReportedMatches)
	}
}

func TestIsEditableText(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]bool{"": true, "héllo\n": true, "a\x00b": false, "\xff\xfe": false} {
		if got := isEditableText([]byte(in)); got != want {
			t.Errorf("isEditableText(%q) = %v; want %v", in, got, want)
		}
	}
}
