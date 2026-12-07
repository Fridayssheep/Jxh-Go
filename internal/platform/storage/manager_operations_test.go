package storage

import (
	"testing"
	"time"

	"github.com/zjutjh/jxh-go/internal/groups/joinrequests"
)

func TestAutomaticReviewFailureState(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	t.Run("retry disabled keeps old auto-review behavior", func(t *testing.T) {
		retries, after, paused := automaticReviewFailureState(3, false, 5, at)
		if retries != 0 || after != nil || paused {
			t.Fatalf("got retries=%d after=%v paused=%v", retries, after, paused)
		}
	})
	t.Run("retry enabled schedules backoff", func(t *testing.T) {
		retries, after, paused := automaticReviewFailureState(1, true, 5, at)
		if retries != 2 || after == nil || paused {
			t.Fatalf("got retries=%d after=%v paused=%v", retries, after, paused)
		}
		expected := at.Add(joinrequests.AutomaticRetryBackoff(2))
		if !after.Equal(expected) {
			t.Fatalf("after=%s want %s", after, expected)
		}
	})
	t.Run("retry exhausted pauses", func(t *testing.T) {
		retries, after, paused := automaticReviewFailureState(5, true, 5, at)
		if retries != 5 || after != nil || !paused {
			t.Fatalf("got retries=%d after=%v paused=%v", retries, after, paused)
		}
	})
}
