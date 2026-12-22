package job

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestTaskQueueAddWithSlots(t *testing.T) {
	own := make(chan struct{}, 1)
	other := make(chan struct{}, 3)
	p := createProgress(NewManager(), &Job{})
	tq := NewTaskQueue(context.Background(), &p, 20, own)

	var running, most, done atomic.Int32
	for i := 0; i < 12; i++ {
		tq.AddWithSlots(other, "", func(ctx context.Context) {
			n := running.Add(1)
			for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
			}
			time.Sleep(5 * time.Millisecond)
			running.Add(-1)
			done.Add(1)
		})
	}
	tq.Close()
	tq.Wait()

	assert.Equal(t, int32(12), done.Load())
	assert.Equal(t, int32(3), most.Load(), "limited by its own slots, not those of the queue")
	assert.Empty(t, own)
	assert.Empty(t, other)
}
