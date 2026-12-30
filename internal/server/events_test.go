// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"testing"
	"time"
)

func TestBusPublishSubscribe(t *testing.T) {
	b := NewBus()
	ch := b.subscribe()
	defer b.unsubscribe(ch)

	b.Publish("collector.updated", map[string]int{"entities": 3})

	select {
	case ev := <-ch:
		if ev.Type != "collector.updated" {
			t.Fatalf("event type = %q", ev.Type)
		}
		if ev.TS == "" {
			t.Fatal("event missing timestamp")
		}
	case <-time.After(time.Second):
		t.Fatal("no event received")
	}
}

func TestBusDropsWhenSubscriberIsSlow(t *testing.T) {
	b := NewBus()
	ch := b.subscribe()
	defer b.unsubscribe(ch)

	// Publish more than the buffer holds; none of these may block.
	done := make(chan struct{})
	go func() {
		for range 100 {
			b.Publish("tick", nil)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Publish blocked on a slow subscriber")
	}
}
