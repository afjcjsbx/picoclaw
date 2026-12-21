package tokenizer

import (
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func TestEstimateMessageTokens_InlineAudioScalesWithSize(t *testing.T) {
	image := providers.Message{Role: "user", Media: []string{"data:image/png;base64,AAAA"}}
	short := providers.Message{Role: "user", Media: []string{"data:audio/wav;base64,AAAA"}}
	// ~10 MB of base64: minutes of speech, not one image.
	long := providers.Message{
		Role:  "user",
		Media: []string{"data:audio/mpeg;base64," + strings.Repeat("A", 10<<20)},
	}

	if got, want := EstimateMessageTokens(short), EstimateMessageTokens(image); got != want {
		t.Fatalf("tiny clip = %d tokens, want the flat per-item cost %d", got, want)
	}
	if got := EstimateMessageTokens(long); got < 20000 {
		t.Fatalf("10 MB clip = %d tokens, want it to cost far more than one image", got)
	}
}
