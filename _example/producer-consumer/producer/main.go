package main

import (
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/golang-queue/nats"

	"github.com/golang-queue/queue"
)

type job struct {
	Message string
}

func (j *job) Bytes() []byte {
	b, err := json.Marshal(j)
	if err != nil {
		panic(err)
	}
	return b
}

func main() {
	taskN := 10

	// define the worker
	w := nats.NewWorker(
		nats.WithAddr("127.0.0.1:4222"),
		nats.WithSubj("example"),
		nats.WithQueue("foobar"),
		// don't subscribe, otherwise NATS would send some of the jobs back here
		nats.WithProducerOnly(),
	)

	// Define the queue without starting it, so that it only sends jobs. Don't use
	// queue.NewPool(0): it starts one worker per CPU, which would take the jobs.
	q, err := queue.NewQueue(
		queue.WithWorker(w),
	)
	if err != nil {
		log.Fatal(err)
	}

	// assign tasks in queue
	for i := range taskN {
		if err := q.Queue(&job{
			Message: fmt.Sprintf("handle the job: %d", i+1),
		}); err != nil {
			log.Fatal(err)
		}
	}

	time.Sleep(1 * time.Second)
	// shutdown the service and notify all the worker
	q.Release()
}
