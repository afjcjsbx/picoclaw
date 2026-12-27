package utils

import "testing"

func TestIsHiddenStyle(t *testing.T) {
	tests := []struct {
		style string
		want  bool
	}{
		{"display: none", true},
		{"DISPLAY : NONE !important", true},
		{"visibility: hidden", true},
		{"visibility: collapse", true},
		{"opacity: 0", true},
		{"opacity:0.0", true},
		{"opacity: 0%", true},
		{"opacity: 0.5", false},
		{"font-size: 0px", false},
		{"width: 0px; height: 0em", false},
		{"position: absolute; left: -9999px", false},
		{"clip: rect(0, 0, 0, 0)", false},
		{"color: red; background: white", false},
		{"", false},
	}
	for _, tt := range tests {
		t.Run(tt.style, func(t *testing.T) {
			if got := IsHiddenStyle(tt.style); got != tt.want {
				t.Fatalf("IsHiddenStyle(%q) = %v, want %v", tt.style, got, tt.want)
			}
		})
	}
}

func TestIsHiddenClass(t *testing.T) {
	if !IsHiddenClass("sr-only") || !IsHiddenClass("foo visually-hidden bar") || IsHiddenClass("visible") {
		t.Fatal("IsHiddenClass mismatch")
	}
}

func TestHtmlToMarkdownHiddenCSS(t *testing.T) {
	input := `<div style="display:none">display noise</div>` +
		`<div style="visibility: hidden">visibility noise</div>` +
		`<span style="opacity:0">opacity noise</span>` +
		`<span style="font-size:0px">small text</span>` +
		`<div style="position:absolute;left:-9999px">offscreen text</div>` +
		`<p style="display:block">Visible text</p>`
	got, err := HtmlToMarkdown(input)
	if err != nil {
		t.Fatal(err)
	}
	want := "small textoffscreen text\n\nVisible text"
	if got != want {
		t.Fatalf("HtmlToMarkdown() = %q, want %q", got, want)
	}
}
