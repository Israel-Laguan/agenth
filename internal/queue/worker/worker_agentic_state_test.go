package worker

import (
	"runtime"
	"testing"
	"time"
	"weak"
)

func TestHarnessStateIsPerWorkerAndDroppedOnCollect(t *testing.T) {
	a, b := &Worker{}, &Worker{}
	first := a.h()
	if a.h() != first {
		t.Fatal("h() returned different state for the same worker")
	}
	if a.h() == b.h() {
		t.Fatal("two workers share harness state")
	}
	runtime.KeepAlive(b)

	key := weak.Make(a)
	a = nil
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if _, ok := harnessStates.Load(key); !ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("harness state not dropped after the worker was collected")
}
