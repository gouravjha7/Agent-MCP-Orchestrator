package control

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestSlowEventSinkDoesNotBlockCommandsOrReconciliation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	blockedSink := make(chan struct{})
	commandRan := make(chan struct{}, 1)
	reconcileRan := make(chan struct{}, 1)
	finished := make(chan struct{})
	var started sync.Once
	checkProgress := func(result chan<- struct{}) func(context.Context) {
		return func(context.Context) {
			select {
			case <-blockedSink:
				select {
				case result <- struct{}{}:
				default:
				}
			default:
			}
		}
	}
	go func() {
		runDispatchPumps(ctx,
			dispatchPump{time.Millisecond, func(ctx context.Context) {
				started.Do(func() { close(blockedSink) })
				<-ctx.Done() // Represents an unresponsive SQS call until its deadline.
			}},
			dispatchPump{time.Millisecond, checkProgress(commandRan)},
			dispatchPump{time.Millisecond, checkProgress(reconcileRan)},
		)
		close(finished)
	}()
	for name, progress := range map[string]<-chan struct{}{"event sink entered": blockedSink, "command delivery": commandRan, "reconciliation": reconcileRan} {
		select {
		case <-progress:
		case <-time.After(time.Second):
			t.Fatalf("%s was blocked by the event sink", name)
		}
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("dispatch pumps did not stop on cancellation")
	}
}
