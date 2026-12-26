package nats

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime"
	"testing"
	"time"

	"github.com/golang-queue/queue"
	"github.com/golang-queue/queue/core"
	"github.com/golang-queue/queue/job"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.uber.org/goleak"
)

const testMessage = "foo"

var host = nats.DefaultURL

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

type mockMessage struct {
	Message string
}

func (m mockMessage) Bytes() []byte {
	return []byte(m.Message)
}

func setupNatsContainer(ctx context.Context, t *testing.T) (testcontainers.Container, string) {
	req := testcontainers.ContainerRequest{
		Image: "nats:2.10",
		ExposedPorts: []string{
			"4222/tcp", // client port
			"6222/tcp", // cluster port
			"8222/tcp", // monitoring port
		},
		WaitingFor: wait.ForLog("Server is ready"),
	}
	natsC, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	require.NoError(t, err)

	endpoint, err := natsC.Endpoint(ctx, "")
	require.NoError(t, err)

	return natsC, endpoint
}

func TestDefaultFlow(t *testing.T) {
	ctx := t.Context()
	natsC, endpoint := setupNatsContainer(ctx, t)
	defer testcontainers.CleanupContainer(t, natsC)

	m := &mockMessage{
		Message: testMessage,
	}
	w := NewWorker(
		WithAddr(endpoint),
		WithSubj("test"),
		WithQueue("test"),
	)
	q, err := queue.NewQueue(
		queue.WithWorker(w),
		queue.WithWorkerCount(1),
	)
	require.NoError(t, err)
	require.NoError(t, q.Queue(m))
	require.NoError(t, q.Queue(m))
	q.Start()
	time.Sleep(500 * time.Millisecond)
	q.Release()
}

func TestClusteredHost(t *testing.T) {
	m := &mockMessage{
		Message: testMessage,
	}
	w := NewWorker(
		WithAddr(host, "nats://localhost:4223"),
		WithSubj("test"),
		WithQueue("cluster"),
	)
	q, err := queue.NewQueue(
		queue.WithWorker(w),
		queue.WithWorkerCount(1),
	)
	require.NoError(t, err)
	require.NoError(t, q.Queue(m))
	require.NoError(t, q.Queue(m))
	q.Start()
	time.Sleep(500 * time.Millisecond)
	q.Release()
}

func TestShutdown(t *testing.T) {
	w := NewWorker(
		WithAddr(host),
		WithSubj("test"),
		WithQueue("test"),
	)
	q, err := queue.NewQueue(
		queue.WithWorker(w),
		queue.WithWorkerCount(2),
	)
	require.NoError(t, err)
	q.Start()
	time.Sleep(1 * time.Second)
	q.Shutdown()
	// check shutdown once
	q.Shutdown()
	q.Wait()
}

func TestCustomFuncAndWait(t *testing.T) {
	ctx := t.Context()
	natsC, endpoint := setupNatsContainer(ctx, t)
	defer testcontainers.CleanupContainer(t, natsC)
	m := &mockMessage{
		Message: testMessage,
	}
	w := NewWorker(
		WithAddr(endpoint),
		WithSubj("test"),
		WithQueue("test"),
		WithRunFunc(func(ctx context.Context, m core.TaskMessage) error {
			log.Println("show message: " + string(m.Payload()))
			time.Sleep(500 * time.Millisecond)
			return nil
		}),
	)
	q, err := queue.NewQueue(
		queue.WithWorker(w),
		queue.WithWorkerCount(2),
	)
	require.NoError(t, err)
	q.Start()
	time.Sleep(100 * time.Millisecond)
	require.NoError(t, q.Queue(m))
	require.NoError(t, q.Queue(m))
	require.NoError(t, q.Queue(m))
	require.NoError(t, q.Queue(m))
	time.Sleep(600 * time.Millisecond)
	q.Shutdown()
	q.Wait()
	// you will see the execute time > 1000ms
}

func TestEnqueueJobAfterShutdown(t *testing.T) {
	ctx := t.Context()
	natsC, endpoint := setupNatsContainer(ctx, t)
	defer testcontainers.CleanupContainer(t, natsC)
	m := mockMessage{
		Message: testMessage,
	}
	w := NewWorker(
		WithAddr(endpoint),
	)
	q, err := queue.NewQueue(
		queue.WithWorker(w),
		queue.WithWorkerCount(2),
	)
	require.NoError(t, err)
	q.Start()
	time.Sleep(50 * time.Millisecond)
	q.Shutdown()
	// can't queue task after shutdown
	err = q.Queue(m)
	require.Error(t, err)
	assert.Equal(t, queue.ErrQueueShutdown, err)
	q.Wait()
}

func TestJobReachTimeout(t *testing.T) {
	ctx := t.Context()
	natsC, endpoint := setupNatsContainer(ctx, t)
	defer testcontainers.CleanupContainer(t, natsC)
	m := mockMessage{
		Message: testMessage,
	}
	w := NewWorker(
		WithAddr(endpoint),
		WithSubj("JobReachTimeout"),
		WithQueue("test"),
		WithRunFunc(func(ctx context.Context, m core.TaskMessage) error {
			for {
				select {
				case <-ctx.Done():
					log.Println("get data:", string(m.Payload()))
					if errors.Is(ctx.Err(), context.Canceled) {
						log.Println("queue has been shutdown and cancel the job")
					} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
						log.Println("job deadline exceeded")
					}
					return nil
				default:
				}
				time.Sleep(50 * time.Millisecond)
			}
		}),
	)
	q, err := queue.NewQueue(
		queue.WithWorker(w),
		queue.WithWorkerCount(2),
	)
	require.NoError(t, err)
	q.Start()
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, q.Queue(m, job.AllowOption{
		Timeout: job.Time(20 * time.Millisecond),
	}))
	time.Sleep(100 * time.Millisecond)
	q.Shutdown()
	q.Wait()
}

func TestCancelJobAfterShutdown(t *testing.T) {
	ctx := t.Context()
	natsC, endpoint := setupNatsContainer(ctx, t)
	defer testcontainers.CleanupContainer(t, natsC)
	m := mockMessage{
		Message: "test",
	}
	w := NewWorker(
		WithAddr(endpoint),
		WithSubj("CancelJob"),
		WithQueue("test"),
		WithLogger(queue.NewLogger()),
		WithRunFunc(func(ctx context.Context, m core.TaskMessage) error {
			for {
				select {
				case <-ctx.Done():
					log.Println("get data:", string(m.Payload()))
					if errors.Is(ctx.Err(), context.Canceled) {
						log.Println("queue has been shutdown and cancel the job")
					} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
						log.Println("job deadline exceeded")
					}
					return nil
				default:
				}
				time.Sleep(50 * time.Millisecond)
			}
		}),
	)
	q, err := queue.NewQueue(
		queue.WithWorker(w),
		queue.WithWorkerCount(2),
	)
	require.NoError(t, err)
	q.Start()
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, q.Queue(m, job.AllowOption{
		Timeout: job.Time(150 * time.Millisecond),
	}))
	time.Sleep(100 * time.Millisecond)
	q.Shutdown()
	q.Wait()
}

func TestGoroutineLeak(t *testing.T) {
	ctx := t.Context()
	natsC, endpoint := setupNatsContainer(ctx, t)
	defer testcontainers.CleanupContainer(t, natsC)
	m := mockMessage{
		Message: testMessage,
	}
	w := NewWorker(
		WithAddr(endpoint),
		WithSubj("GoroutineLeak"),
		WithQueue("test"),
		WithLogger(queue.NewEmptyLogger()),
		WithRunFunc(func(ctx context.Context, m core.TaskMessage) error {
			for {
				select {
				case <-ctx.Done():
					log.Println("get data:", string(m.Payload()))
					if errors.Is(ctx.Err(), context.Canceled) {
						log.Println("queue has been shutdown and cancel the job")
					} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
						log.Println("job deadline exceeded")
					}
					return nil
				default:
					log.Println("get data:", string(m.Payload()))
					time.Sleep(50 * time.Millisecond)
					return nil
				}
			}
		}),
	)
	q, err := queue.NewQueue(
		queue.WithLogger(queue.NewEmptyLogger()),
		queue.WithWorker(w),
		queue.WithWorkerCount(10),
	)
	require.NoError(t, err)
	q.Start()
	time.Sleep(50 * time.Millisecond)
	for i := range 500 {
		m.Message = fmt.Sprintf("foobar: %d", i+1)
		require.NoError(t, q.Queue(m))
	}
	time.Sleep(400 * time.Millisecond)
	q.Shutdown()
	q.Wait()
	t.Log("number of goroutines:", runtime.NumGoroutine())
}

func TestGoroutinePanic(t *testing.T) {
	ctx := t.Context()
	natsC, endpoint := setupNatsContainer(ctx, t)
	defer testcontainers.CleanupContainer(t, natsC)
	m := mockMessage{
		Message: testMessage,
	}
	w := NewWorker(
		WithAddr(endpoint),
		WithSubj("GoroutinePanic"),
		WithRunFunc(func(ctx context.Context, m core.TaskMessage) error {
			panic("missing something")
		}),
	)
	q, err := queue.NewQueue(
		queue.WithWorker(w),
		queue.WithWorkerCount(2),
	)
	require.NoError(t, err)
	q.Start()
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, q.Queue(m))
	require.NoError(t, q.Queue(m))
	time.Sleep(2 * time.Second)
	q.Shutdown()
	require.Error(t, q.Queue(m))
	q.Wait()
}

func TestReQueueTaskInWorkerBeforeShutdown(t *testing.T) {
	ctx := t.Context()
	natsC, endpoint := setupNatsContainer(ctx, t)
	defer testcontainers.CleanupContainer(t, natsC)
	job := &job.Message{
		Body: []byte("foo"),
	}
	w := NewWorker(
		WithAddr(endpoint),
		WithSubj("test02"),
		WithQueue("test02"),
	)

	require.NoError(t, w.Queue(job))
	time.Sleep(500 * time.Millisecond)
	// see "re-queue the current task" message
	require.NoError(t, w.Shutdown())
}

// receiveJobs waits for n jobs and returns their payloads.
func receiveJobs(t *testing.T, got <-chan string, n int) []string {
	t.Helper()
	jobs := make([]string, 0, n)
	for range n {
		select {
		case s := <-got:
			jobs = append(jobs, s)
		case <-time.After(10 * time.Second):
			require.FailNow(t, "missing jobs", "received %d of %d", len(jobs), n)
		}
	}
	return jobs
}

func TestJobsAreProcessed(t *testing.T) {
	ctx := t.Context()
	natsC, endpoint := setupNatsContainer(ctx, t)
	defer testcontainers.CleanupContainer(t, natsC)

	got := make(chan string, 10)
	runFunc := WithRunFunc(func(_ context.Context, m core.TaskMessage) error {
		got <- string(m.Payload())
		return nil
	})

	t.Run("queued before start", func(t *testing.T) {
		q, err := queue.NewQueue(
			queue.WithWorker(
				NewWorker(WithAddr(endpoint), WithSubj("before"), WithQueue("before"), runFunc),
			),
			queue.WithWorkerCount(1),
		)
		require.NoError(t, err)
		defer q.Release()

		require.NoError(t, q.Queue(mockMessage{Message: "a"}))
		require.NoError(t, q.Queue(mockMessage{Message: "b"}))
		q.Start()
		assert.ElementsMatch(t, []string{"a", "b"}, receiveJobs(t, got, 2))
	})

	t.Run("separate producer", func(t *testing.T) {
		consumer := queue.NewPool(
			1,
			queue.WithWorker(
				NewWorker(WithAddr(endpoint), WithSubj("split"), WithQueue("split"), runFunc),
			),
		)
		defer consumer.Release()

		w := NewWorker(
			WithAddr(endpoint),
			WithSubj("split"),
			WithQueue("split"),
			WithProducerOnly(),
		)
		producer, err := queue.NewQueue(queue.WithWorker(w))
		require.NoError(t, err)
		defer producer.Release()

		// NATS picks a random subscriber for each job, so queue several.
		var want []string
		for i := range 10 {
			want = append(want, fmt.Sprintf("job %d", i))
			require.NoError(t, producer.Queue(mockMessage{Message: want[i]}))
		}
		assert.ElementsMatch(t, want, receiveJobs(t, got, len(want)))

		_, err = w.Request()
		assert.Equal(t, queue.ErrNoTaskInQueue, err)
	})
}
