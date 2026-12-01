package forward

import (
	"context"
	"sync"
	"testing"

	"phenix/app"
	"phenix/util/polltest"
	"phenix/util/pubsub"
)

// TestForwardsWaitForPhenixUI is a regression test: the package subscribed to
// the create-tunnel topic in init, so in every phenix process. Only Start,
// which phenix ui calls, subscribes, until its context ends.
//
//nolint:paralleltest // reads the process-wide subscriptions, and replaces the store, minimega and the forwards
func TestForwardsWaitForPhenixUI(t *testing.T) {
	useForwards(t, nil, nil)

	if pubsub.HasSubscribers(app.CreateTunnelTopic) {
		t.Fatal("the forward package subscribes to autotunnels before Start")
	}

	startOnce = sync.Once{}
	t.Cleanup(func() { startOnce = sync.Once{} })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	Start(ctx)

	if !pubsub.HasSubscribers(app.CreateTunnelTopic) {
		t.Error("the forward package does not subscribe to autotunnels in Start")
	}

	cancel()

	polltest.Until(t, "Start's subscription and goroutines ending", func() bool {
		return !pubsub.HasSubscribers(app.CreateTunnelTopic) && !reconcilerRuns()
	})
}
