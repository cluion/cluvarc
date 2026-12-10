package events_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cluion/cluvarc/events"
)

type userCreated struct{ ID int64 }

type userDeleted struct{ ID int64 }

var errBoom = errors.New("boom")

func TestPublishRunsEveryListenerInOrder(t *testing.T) {
	bus := events.NewBus()
	var got []string
	events.Listen(bus, func(_ context.Context, e userCreated) error {
		got = append(got, "first")
		return errBoom
	})
	events.Listen(bus, func(context.Context, userCreated) error {
		got = append(got, "second")
		panic("listener bug")
	})
	events.Listen(bus, func(_ context.Context, e userCreated) error {
		got = append(got, "third")
		if e.ID != 7 {
			t.Errorf("event = %+v", e)
		}
		return nil
	})
	events.Listen(bus, func(context.Context, userDeleted) error {
		got = append(got, "other type")
		return nil
	})

	err := events.Publish(context.Background(), bus, userCreated{ID: 7})
	if !slices.Equal(got, []string{"first", "second", "third"}) {
		t.Fatalf("listeners ran %v", got)
	}
	if !errors.Is(err, errBoom) || !strings.Contains(err.Error(), "panic: listener bug") {
		t.Fatalf("Publish error = %v, want both failures", err)
	}
	if !strings.Contains(err.Error(), "events_test.go") {
		t.Fatalf("Publish error = %v, want the panic's stack trace", err)
	}
	if !strings.Contains(err.Error(), "events: events_test.userCreated: listener github.com/cluion/cluvarc/events_test.TestPublishRunsEveryListenerInOrder.func1: boom") {
		t.Fatalf("error should name the event and the listener: %v", err)
	}
}

func TestPublishWithoutListeners(t *testing.T) {
	if err := events.Publish(context.Background(), events.NewBus(), userDeleted{}); err != nil {
		t.Fatal(err)
	}
}

func TestListenRejectsNil(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Listen should panic on a nil listener")
		}
	}()
	events.Listen[userCreated](events.NewBus(), nil)
}

func TestConcurrentListenAndPublish(t *testing.T) {
	bus := events.NewBus()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			events.Listen(bus, func(context.Context, userCreated) error { return nil })
		}
	}()
	for range 100 {
		if err := events.Publish(context.Background(), bus, userCreated{}); err != nil {
			t.Fatal(err)
		}
	}
	<-done
}
