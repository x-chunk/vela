package api

import (
	"strings"
	"testing"
)

func TestTextEditRequestValidate(t *testing.T) {
	t.Parallel()
	many := make([]TextEdit, MaxTextEdits+1)
	for i := range many {
		many[i] = TextEdit{OldText: "a", NewText: "b"}
	}
	tests := []struct {
		name    string
		req     TextEditRequest
		wantErr string
	}{
		{"one edit", TextEditRequest{Edits: []TextEdit{{OldText: "a", NewText: "b"}}}, ""},
		{"deletion", TextEditRequest{Edits: []TextEdit{{OldText: "a"}}}, ""},
		{"limit", TextEditRequest{Edits: many[:MaxTextEdits]}, ""},
		{"no edits", TextEditRequest{}, "at least one edit"},
		{"too many", TextEditRequest{Edits: many}, "at most 64 edits"},
		{"empty old_text", TextEditRequest{Edits: []TextEdit{{NewText: "b"}}}, "edit 0: old_text must not be empty"},
		{"no-op", TextEditRequest{Edits: []TextEdit{{OldText: "a", NewText: "b"}, {OldText: "x", NewText: "x"}}}, "edit 1: old_text and new_text are equal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.req.Validate()
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("Validate() = %v; want nil", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("Validate() = %v; want an error containing %q", err, tt.wantErr)
			}
		})
	}
}
