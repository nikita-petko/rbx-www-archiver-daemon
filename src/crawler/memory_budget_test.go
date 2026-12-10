package crawler

import (
	"context"
	"testing"
	"time"
)

func TestAssetMemoryBudgetWaitsForRelease(t *testing.T) {
	budget := &assetMemoryBudget{maxBytes: 10, changed: make(chan struct{})}
	owner := &assetCaptureBudget{}
	if !budget.reserve(context.Background(), 8, 0, owner) {
		t.Fatal("initial reservation failed")
	}

	acquired := make(chan bool, 1)
	go func() {
		acquired <- budget.reserve(context.Background(), 5, 0, owner)
	}()
	select {
	case ok := <-acquired:
		t.Fatalf("reservation acquired before capacity was released: %t", ok)
	case <-time.After(25 * time.Millisecond):
	}

	budget.commit(8, 8)
	budget.release(8, owner)
	select {
	case ok := <-acquired:
		if !ok {
			t.Fatal("reservation failed after capacity was released")
		}
	case <-time.After(time.Second):
		t.Fatal("reservation did not wake after capacity was released")
	}
	budget.commit(5, 5)
	budget.release(5, owner)
}

func TestAssetMemoryBudgetRejectsImpossibleAndCanceledReservations(t *testing.T) {
	budget := &assetMemoryBudget{maxBytes: 10, changed: make(chan struct{})}
	owner := &assetCaptureBudget{}
	if budget.reserve(context.Background(), 11, 0, owner) {
		t.Fatal("reservation larger than the budget unexpectedly succeeded")
	}
	if !budget.reserve(context.Background(), 10, 0, owner) {
		t.Fatal("initial full-budget reservation failed")
	}
	budget.commit(10, 10)

	ctx, cancel := context.WithCancel(context.Background())
	acquired := make(chan bool, 1)
	go func() {
		acquired <- budget.reserve(ctx, 1, 0, owner)
	}()
	cancel()
	select {
	case ok := <-acquired:
		if ok {
			t.Fatal("canceled reservation unexpectedly succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("canceled reservation did not return")
	}
	budget.release(10, owner)
}

func TestAssetMemoryBudgetWaitsForAnotherPage(t *testing.T) {
	budget := &assetMemoryBudget{maxBytes: 10, changed: make(chan struct{})}
	first, second := &assetCaptureBudget{}, &assetCaptureBudget{}
	if !budget.reserve(context.Background(), 6, 0, first) {
		t.Fatal("first page reservation failed")
	}
	budget.commit(6, 6)

	acquired := make(chan bool, 1)
	go func() {
		acquired <- budget.reserve(context.Background(), 6, 0, second)
	}()
	select {
	case ok := <-acquired:
		t.Fatalf("second page acquired memory before first page released it: %t", ok)
	case <-time.After(25 * time.Millisecond):
	}

	budget.release(6, first)
	select {
	case ok := <-acquired:
		if !ok {
			t.Fatal("second page reservation failed after first page released memory")
		}
	case <-time.After(time.Second):
		t.Fatal("second page did not wake after first page released memory")
	}
	budget.commit(6, 6)
	budget.release(6, second)
}
