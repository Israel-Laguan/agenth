package worker

import "testing"

// The daemon builds its worker with NewHostWorker; the core constructor leaves
// the credential hook chain and the tool executor unwired.
func TestNewHostWorker_WiresHarness(t *testing.T) {
	t.Parallel()
	core := NewWorker(nil, nil, nil, nil, nil, WorkerOptions{})
	if core.hooks != nil {
		t.Fatal("core worker must not carry harness hooks")
	}
	host := NewHostWorker(nil, nil, nil, nil, nil, WorkerOptions{})
	if host.hooks == nil || host.h().toolExecutor == nil {
		t.Fatalf("host worker harness unwired: hooks=%v executor=%v", host.hooks, host.h().toolExecutor)
	}
	if host.h().toolExecutor == nil {
		t.Fatal("tool executor not wired")
	}
}
