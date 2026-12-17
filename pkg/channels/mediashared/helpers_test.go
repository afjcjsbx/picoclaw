package mediashared_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	mediashared "github.com/afjcjsbx/picoclaw/pkg/channels/mediashared"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

func TestSanitizeFilename(t *testing.T) {
	t.Parallel()

	cases := []struct{ in, want string }{
		{"", ""},
		{".", ""},
		{"/", ""},
		{"file.txt", "file.txt"},
		{"/some/path/file.txt", "file.txt"},
		{"  file.txt  ", "file.txt"},
	}
	for _, tc := range cases {
		got := mediashared.SanitizeFilename(tc.in)
		if got != tc.want {
			t.Errorf("SanitizeFilename(%q) = %q; want %q", tc.in, got, tc.want)
		}
	}
}

func TestNormalizeContentType(t *testing.T) {
	t.Parallel()

	cases := []struct{ in, want string }{
		{"", ""},
		{"image/jpeg", "image/jpeg"},
		{"IMAGE/JPEG", "image/jpeg"},
		{"text/html; charset=utf-8", "text/html"},
		{"  application/json  ", "application/json"},
	}
	for _, tc := range cases {
		got := mediashared.NormalizeContentType(tc.in)
		if got != tc.want {
			t.Errorf("NormalizeContentType(%q) = %q; want %q", tc.in, got, tc.want)
		}
	}
}

func TestIsGenericContentType(t *testing.T) {
	t.Parallel()

	generic := []string{
		"", "application/octet-stream", "binary/octet-stream",
		"application/unknown", "application/binary",
	}
	for _, ct := range generic {
		if !mediashared.IsGenericContentType(ct) {
			t.Errorf("IsGenericContentType(%q) should be true", ct)
		}
	}

	specific := []string{"image/jpeg", "text/plain", "video/mp4"}
	for _, ct := range specific {
		if mediashared.IsGenericContentType(ct) {
			t.Errorf("IsGenericContentType(%q) should be false", ct)
		}
	}
}

func TestDownloadToTemp_BlocksPrivateRedirect(t *testing.T) {
	t.Parallel()

	var privateHit atomic.Bool
	private := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		privateHit.Store(true)
		_, _ = w.Write([]byte("SECRET"))
	}))
	t.Cleanup(private.Close)

	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, private.URL+"/secret", http.StatusFound)
	}))
	t.Cleanup(public.Close)

	client, err := utils.CreateSafeHTTPClient(utils.SafeHTTPClientOptions{
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("CreateSafeHTTPClient: %v", err)
	}

	noop := func(data []byte, name, ct, resURL, disp string) (string, string) {
		return name, ct
	}
	_, _, _, err = mediashared.DownloadToTemp( //nolint:dogsled
		context.Background(), client, 10<<20, "test", public.URL, "file.bin", noop)
	if err == nil {
		t.Fatal("expected DownloadToTemp to reject redirect to private host")
	}
	if privateHit.Load() {
		t.Fatal("private target was reached via redirect")
	}
	if !strings.Contains(err.Error(), "private or local") &&
		!strings.Contains(err.Error(), "blocked private") {
		t.Fatalf("unexpected error: %v", err)
	}
}
