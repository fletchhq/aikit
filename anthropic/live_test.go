//go:build live

package anthropic_test

import (
	"cmp"
	"os"
	"testing"

	"github.com/fletchhq/aikit"
	"github.com/fletchhq/aikit/anthropic"
)

// TestLiveSmoke calls the real API: go test -tags live with
// ANTHROPIC_API_KEY set (and ANTHROPIC_MODEL to pick the model).
func TestLiveSmoke(t *testing.T) {
	k := os.Getenv("ANTHROPIC_API_KEY")
	if k == "" {
		t.Skip("ANTHROPIC_API_KEY is not set")
	}
	m := anthropic.New(k).Model(cmp.Or(os.Getenv("ANTHROPIC_MODEL"), "claude-haiku-5-5"))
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
