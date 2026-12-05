package aikit_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/fletchhq/aikit"
)

func TestStatusError(t *testing.T) {
	for _, c := range []struct {
		status   int
		want     error
		failover bool
	}{
		{429, aikit.ErrRateLimited, true},
		{402, aikit.ErrInsufficientCredits, true},
		{500, aikit.ErrOverloaded, true},
		{529, aikit.ErrOverloaded, true},
		{400, aikit.ErrInvalidRequest, false},
		{401, aikit.ErrInvalidRequest, false},
		{413, aikit.ErrContextLength, false},
	} {
		err := aikit.StatusError("p", "m", c.status, nil, "", "")
		if !errors.Is(err, c.want) || aikit.Failoverable(err) != c.failover {
			t.Errorf("%d: %v (failoverable %v)", c.status, err, aikit.Failoverable(err))
		}
	}
	h := http.Header{"Retry-After": {"7"}}
	if e := aikit.StatusError("p", "m", 429, h, "rate_limit", "slow down"); e.RetryAfter != 7*time.Second || e.Error() != "p/m: rate limited (HTTP 429, rate_limit): slow down" {
		t.Errorf("got %v, retry %v", e, e.RetryAfter)
	}
	h = http.Header{"Retry-After-Ms": {"1500"}}
	if e := aikit.StatusError("p", "m", 429, h, "", ""); e.RetryAfter != 1500*time.Millisecond {
		t.Errorf("retry-after-ms: %v", e.RetryAfter)
	}
	for _, err := range []error{&aikit.SchemaError{Err: errors.New("x")}, &aikit.GuardrailError{}, aikit.Stop("x"), aikit.ErrContextLength} {
		if aikit.Failoverable(err) {
			t.Errorf("%v is failoverable", err)
		}
	}
	if !errors.Is(aikit.Stop("budget"), aikit.ErrStopped) {
		t.Error("Stop does not match ErrStopped")
	}
}
