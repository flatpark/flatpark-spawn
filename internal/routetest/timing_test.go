//go:build cgo

package routetest

import (
	"testing"
	"time"

	"github.com/flatpark/flatpark-spawn/internal/sandbox"
)

// TestTimingMatchesC: the library and the command agree on how long a
// request to the host may take (the command gives up after
// sandbox.AnswerTimeout, and the library waits a little longer for it
// before it kills it) and on when a policy file is old (route.h).
func TestTimingMatchesC(t *testing.T) {
	if got := time.Duration(AnswerTimeoutMS) * time.Millisecond; got != sandbox.AnswerTimeout {
		t.Errorf("FPS_ANSWER_TIMEOUT_MS is %v, sandbox.AnswerTimeout %v", got, sandbox.AnswerTimeout)
	}
	if got := time.Duration(PolicyRefreshS) * time.Second; got != sandbox.PolicyRefresh {
		t.Errorf("FPS_POLICY_REFRESH is %v, sandbox.PolicyRefresh %v", got, sandbox.PolicyRefresh)
	}
	if HelperWaitMS <= AnswerTimeoutMS {
		t.Errorf("FPS_HELPER_WAIT_MS (%d) must leave the command time to give up itself (%d)", HelperWaitMS, AnswerTimeoutMS)
	}
}
