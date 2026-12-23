package event_processor

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestConvertRepositoryPath(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "With leading slash and mixed case",
			input: "/MyRepo",
			want:  "/myrepo",
		},
		{
			name:  "Without leading slash",
			input: "MyRepo",
			want:  "/myrepo",
		},
		{
			name:  "Already lowercase with leading slash",
			input: "/myrepo",
			want:  "/myrepo",
		},
		{
			name:  "Mixed case with subpath",
			input: "MyRepo/SubPath",
			want:  "/myrepo/subpath",
		},
		{
			name:  "Empty string",
			input: "",
			want:  "/",
		},
		{
			name:  "Only slash",
			input: "/",
			want:  "/",
		},
		{
			name:  "Multiple slashes",
			input: "org/repo/path",
			want:  "/org/repo/path",
		},
		{
			name:  "Uppercase",
			input: "ORG/REPO",
			want:  "/org/repo",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ConvertRepositoryPath(tt.input)
			assert.Equal(t, tt.want, got)
		})
	}
}
