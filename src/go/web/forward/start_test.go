package forward

import (
	"context"
	"testing"

	"phenix/app"
	"phenix/util/polltest"
	"phenix/util/pubsub"
)

// startForwards runs Start, as phenix ui does while it serves, until the test
// ends, and returns once Start subscribed to the create-tunnel topic.
func startForwards(t *testing.T) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		Start(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	polltest.Until(t, "Start subscribes to autotunnels", func() bool {
		return pubsub.HasSubscribers(app.CreateTunnelTopic)
	})
}

// TestForwardsWaitForPhenixUI is a regression test: the package subscribed to
// the create-tunnel topic in init, so in every phenix process, and the startup
// app never warned a CLI start that only phenix ui creates autotunnels.
//
//nolint:paralleltest // reads the process-wide subscriptions
func TestForwardsWaitForPhenixUI(t *testing.T) {
	if pubsub.HasSubscribers(app.CreateTunnelTopic) {
		t.Fatal("the forward package subscribes to autotunnels before Start")
	}

	t.Run("serving", func(t *testing.T) {
		startForwards(t)
	})

	if pubsub.HasSubscribers(app.CreateTunnelTopic) {
		t.Error("the forward package still subscribes to autotunnels after Start returned")
	}
}
