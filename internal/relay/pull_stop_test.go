package relay

import (
	"context"
	"testing"
)

// The delivery that interrupt ends returns an error, which the pull reports as
// its own unless it already counts as stopping.
func TestPullStopIsStoppingWhenItInterruptsADelivery(t *testing.T) {
	stop := newPullStop(func() {})
	if !stop.beginDelivery() {
		t.Fatal("a new pull refused a delivery")
	}
	stop.signal(context.Background(), nil, func() {
		if !stop.isStopping() {
			t.Error("the delivery was interrupted before the pull counted as stopping")
		}
		stop.endDelivery()
	})
}
