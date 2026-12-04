package awsspot

import (
	"sluicework/internal/spot"
	"testing"
	"time"
)

func TestPrivateLifecycleLoggingBackpressureCannotBlockRetirement(t *testing.T) {
	// Model a blocked private-log writer: no one drains this bounded queue.
	queue := make(chan spot.PrivateLifecycle, 64)
	done := make(chan struct{})
	go func() {
		for range 10000 {
			queueLifecycle(queue, spot.PrivateLifecycle{Version: 1})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("optional private log blocked control plane")
	}
	if len(queue) != 64 {
		t.Fatal("unbounded private log queue")
	}
}
