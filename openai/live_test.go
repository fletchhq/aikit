//go:build live

package openai_test

import (
	"cmp"
	"os"
	"testing"

	"github.com/fletchhq/aikit"
	"github.com/fletchhq/aikit/openai"
)

// TestLiveSmoke calls the real API: go test -tags live with
// OPENAI_API_KEY set (and OPENAI_MODEL to pick the model).
func TestLiveSmoke(t *testing.T) {
	k := os.Getenv("OPENAI_API_KEY")
	if k == "" {
		t.Skip("OPENAI_API_KEY is not set")
	}
	m := openai.New(k).Model(cmp.Or(os.Getenv("OPENAI_MODEL"), "gpt-5.4-mini"))
	res, err := aikit.GenerateText(ctx, m, aikit.User("Reply with exactly: pong"), aikit.WithMaxTokens(64))
	if err != nil {
		t.Fatal(err)
	}
	if res.Text() == "" || res.Usage.Input == 0 {
		t.Errorf("res = %+v", res)
	}
	if _, err := aikit.Collect(aikit.StreamText(ctx, m, aikit.User("Say hi"), aikit.WithMaxTokens(64))); err != nil {
		t.Fatal(err)
	}
}
