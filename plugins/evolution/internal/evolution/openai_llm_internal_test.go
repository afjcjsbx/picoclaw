package evolution

import "testing"

func TestIsOpenCodeGoBaseURL(t *testing.T) {
	for _, value := range []string{
		"https://opencode.ai/inference/go",
		"https://opencode.ai/inference/go/openai/v1",
	} {
		if !isOpenCodeGoBaseURL(value) {
			t.Fatalf("isOpenCodeGoBaseURL(%q) = false", value)
		}
	}
	if isOpenCodeGoBaseURL("https://api.openai.com/v1") {
		t.Fatal("isOpenCodeGoBaseURL matched an unrelated endpoint")
	}
}
