package textutil

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSplitFrontmatter(t *testing.T) {
	tests := []struct {
		name        string
		content     string
		frontmatter string
		body        string
		found       bool
	}{
		{"lf", "---\na: 1\n---\n\n# T\n", "a: 1", "# T\n", true},
		{"crlf", "---\r\na: 1\r\n---\r\n\r\n# T", "a: 1", "# T", true},
		{"classic mac", "---\ra: 1\r---\r\r# T", "a: 1", "# T", true},
		{"trailing whitespace on delimiters", "--- \na: 1\n---\t\nbody", "a: 1", "body", true},
		{"multiline frontmatter", "---\na: 1\nb: 2\n---\nbody\nmore", "a: 1\nb: 2", "body\nmore", true},
		{"empty block", "---\n---\nbody", "", "body", true},
		{"no frontmatter", "# T\n\nbody", "", "# T\n\nbody", false},
		{"unclosed returns content unchanged", "---\na: 1\nbody\r\n", "", "---\na: 1\nbody\r\n", false},
		{"leading whitespace is not a delimiter", " ---\na: 1\n---\nbody", "", " ---\na: 1\n---\nbody", false},
		{"empty", "", "", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			frontmatter, body, found := SplitFrontmatter(tc.content)
			assert.Equal(t, tc.frontmatter, frontmatter)
			assert.Equal(t, tc.body, body)
			assert.Equal(t, tc.found, found)
		})
	}
}
