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
		{"font-size: 0px", true},
		{"width: 0px; height: 0em", true},
		{"max-height: 0", true},
		{"mso-hide: all", true},
		{"position: absolute; left: -9999px", true},
		{"position:fixed;top:-10000px", true},
		{"text-indent: -9999px", true},
		{"clip: rect(0, 0, 0, 0)", true},
		{"clip-path: inset(50%)", true},
		{"opacity: 0.5", false},
		{"font-size: 12px", false},
		{"width: 0%", true},
		{"left: -9999px", false},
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
		`<span style="font-size:0px">font noise</span>` +
		`<div style="position:absolute;left:-9999px">offscreen noise</div>` +
		`<p style="display:block">Visible text</p>`
	got, err := HtmlToMarkdown(input)
	if err != nil {
		t.Fatal(err)
	}
	if got != "Visible text" {
		t.Fatalf("HtmlToMarkdown() = %q, want Visible text", got)
	}
}
