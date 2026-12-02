package tablemd

import (
	"testing"
)

func TestSplitContentWithTables_NoTable(t *testing.T) {
	segs := SplitContentWithTables("Just some text")
	if len(segs) != 1 || segs[0].IsTable {
		t.Fatalf("expected 1 non-table segment, got %v", segs)
	}
}

func TestSplitContentWithTables(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		wantSegs int
		wantTbl  int
	}{
		{
			name:     "no table",
			content:  "Just some text\nwith multiple lines",
			wantSegs: 1,
			wantTbl:  0,
		},
		{
			name:     "simple table",
			content:  "| A | B |\n|---|---|\n| 1 | 2 |",
			wantSegs: 1,
			wantTbl:  1,
		},
		{
			name:     "text before table",
			content:  "Intro text\n\n| A | B |\n|---|---|\n| 1 | 2 |",
			wantSegs: 2,
			wantTbl:  1,
		},
		{
			name:     "text before and after table",
			content:  "Before\n\n| A | B |\n|---|---|\n| 1 | 2 |\n\nAfter",
			wantSegs: 3,
			wantTbl:  1,
		},
		{
			name:     "multiple tables",
			content:  "First table:\n\n| A | B |\n|---|---|\n| 1 | 2 |\n\nSecond table:\n\n| X | Y |\n|---|---|\n| 3 | 4 |",
			wantSegs: 4,
			wantTbl:  2,
		},
		{
			name:     "table inside code block is not extracted",
			content:  "```\n| A | B |\n|---|---|\n| 1 | 2 |\n```",
			wantSegs: 1,
			wantTbl:  0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			segs := SplitContentWithTables(tt.content)
			if len(segs) != tt.wantSegs {
				t.Errorf("got %d segments, want %d", len(segs), tt.wantSegs)
			}
			tableCount := 0
			for _, s := range segs {
				if s.IsTable {
					tableCount++
				}
			}
			if tableCount != tt.wantTbl {
				t.Errorf("got %d tables, want %d", tableCount, tt.wantTbl)
			}
		})
	}
}

func TestParseTableRow(t *testing.T) {
	tests := []struct {
		line string
		want []string
	}{
		{"| A | B | C |", []string{"A", "B", "C"}},
		{"|A|B|C|", []string{"A", "B", "C"}},
		{"| foo | bar |", []string{"foo", "bar"}},
		{"", nil},
	}

	for _, tt := range tests {
		got := ParseTableRow(tt.line)
		if len(got) != len(tt.want) {
			t.Errorf("ParseTableRow(%q): got %v, want %v", tt.line, got, tt.want)
			continue
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Errorf("ParseTableRow(%q)[%d]: got %q, want %q", tt.line, i, got[i], tt.want[i])
			}
		}
	}
}

func TestIsSeparatorRow(t *testing.T) {
	tests := []struct {
		line string
		want bool
	}{
		{"|---|---|", true},
		{"| --- | --- |", true},
		{"|:---|---:|", true},
		{"| :---: | :---: |", true},
		{"| A | B |", false},
		{"| foo | bar |", false},
	}

	for _, tt := range tests {
		got := IsSeparatorRow(tt.line)
		if got != tt.want {
			t.Errorf("IsSeparatorRow(%q): got %v, want %v", tt.line, got, tt.want)
		}
	}
}
