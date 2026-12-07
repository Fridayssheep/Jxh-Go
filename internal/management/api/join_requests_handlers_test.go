package adminapi

import (
	"testing"
	"time"

	"github.com/zjutjh/jxh-go/internal/groups/joinrequests"
)

func TestJoinRequestRetryableMatchesStoreEligibility(t *testing.T) {
	base := joinrequests.Request{
		SubType: joinrequests.SubTypeAdd, ObservedStatus: joinrequests.ObservedPending,
		DecisionStatus: joinrequests.DecisionPending, RequestedAt: time.Now().UTC(),
		AIParse: joinrequests.AIParseResult{Status: joinrequests.AIParseFailed},
		Retry: joinrequests.RetryState{
			LegacyStatusPending: true, PolicyActive: true, PolicyCutoffPassed: true, RuleActivated: true,
		},
	}
	if !joinRequestRetryable(base) {
		t.Fatal("expected retryable base request")
	}
	for _, mutate := range []func(*joinrequests.Request){
		func(value *joinrequests.Request) { value.Retry.PolicyActive = false },
		func(value *joinrequests.Request) { value.Retry.AutomaticReviewFailed = true },
		func(value *joinrequests.Request) { value.Retry.LegacyStatusPending = false },
		func(value *joinrequests.Request) { value.Retry.PolicyCutoffPassed = false },
		func(value *joinrequests.Request) { value.Retry.RuleActivated = false },
		func(value *joinrequests.Request) { value.DecisionStatus = joinrequests.DecisionApproved },
	} {
		value := base
		mutate(&value)
		if joinRequestRetryable(value) {
			t.Fatalf("request must not be retryable: %+v", value)
		}
	}
}
