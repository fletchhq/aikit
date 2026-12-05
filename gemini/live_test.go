//go:build live

package gemini_test

import (
	"cmp"
	"os"
	"testing"

	"github.com/fletchhq/aikit"
	"github.com/fletchhq/aikit/gemini"
)

// TestLiveSmoke calls the real API: go test -tags live with GEMINI_API_KEY
// set (and GEMINI_MODEL to pick the model).
func TestLiveSmoke(t *testing.T) {
	k := os.Getenv("GEMINI_API_KEY")
	if k == "" {
		t.Skip("GEMINI_API_KEY is not set")
	}
	m := gemini.New(k).Model(cmp.Or(os.Getenv("GEMINI_MODEL"), "gemini-2.5-flash"))
	res, err := aikit.GenerateText(ctx, m, aikit.User("Reply with exactly: pong"), aikit.WithMaxTokens(256))
	if err != nil {
		t.Fatal(err)
	}
	if res.Text() == "" || res.Usage.Input == 0 {
		t.Errorf("res = %+v", res)
	}
	if _, err := aikit.Collect(aikit.StreamText(ctx, m, aikit.User("Say hi"), aikit.WithMaxTokens(256))); err != nil {
		t.Fatal(err)
	}
}
