package main

import (
	"slices"
	"sync"
	"testing"
	"time"
)

func TestStopBackgroundFinishesBeforeReturn(t *testing.T) {
	var mu sync.Mutex
	var events []string
	note := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, s)
	}
	workerDone, reportsDone := make(chan struct{}), make(chan struct{})
	stopWorker := func() {
		note("stop worker")
		go func() { time.Sleep(20 * time.Millisecond); note("worker done"); close(workerDone) }()
		go func() { time.Sleep(20 * time.Millisecond); note("reports done"); close(reportsDone) }()
	}
	// A slow, synchronous hub close stands in for waiting on a running generation.
	closeHub := func() { time.Sleep(50 * time.Millisecond); note("hub closed") }

	stopBackground(stopWorker, closeHub, workerDone, reportsDone)
	note("db closed") // what the deferred conn.Close does after stopBackground returns

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 5 || events[0] != "stop worker" || events[4] != "db closed" || !slices.Contains(events[:4], "hub closed") {
		t.Fatalf("events = %v", events)
	}
}
