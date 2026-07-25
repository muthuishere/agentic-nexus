package cli

// 4.5: the worker profile. Two claims, both asserted directly: a due schedule
// still fires, and nothing is listening on the port this project would otherwise
// bind.

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/store"
)

// freePort reserves and releases a port, giving a number nothing is bound to.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// startWorker runs `serve --worker` in the background and waits for readiness
// (an EMPTY address — a worker has no address by construction).
func startWorker(t *testing.T, a *App, args ...string) func() {
	t.Helper()
	ready := make(chan string, 1)
	a.Ready = func(addr string) { ready <- addr }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- a.Main(ctx, args) }()
	select {
	case addr := <-ready:
		if addr != "" {
			cancel()
			t.Fatalf("a worker reported a bound address %q; it must bind nothing", addr)
		}
	case code := <-done:
		cancel()
		t.Fatalf("worker exited (%d) instead of becoming ready", code)
	case <-time.After(20 * time.Second):
		cancel()
		t.Fatal("worker never became ready")
	}
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("worker did not shut down")
		}
	}
}

func TestWorkerRunsSchedulerAndBindsNoPort(t *testing.T) {
	llm := fakeLLMServer(t, "the nightly summary")
	a, _, errBuf := newApp(t)
	scaffold(t, a, llm)
	// Fire fast enough for a test; the seam exists only for that.
	a.TickInterval = 20 * time.Millisecond

	port := freePort(t)
	cfg, err := Resolve(a.Dir, Overrides{Port: port})
	if err != nil {
		t.Fatal(err)
	}

	// Inject a DUE schedule for the scaffolded agent, straight into the store.
	st, err := a.openStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSchedule(store.Schedule{
		Agent:     "example",
		Cron:      "* * * * *",
		Prompt:    "summarise the day",
		Source:    store.ScheduleSourceTool,
		NextRun:   time.Now().UTC().Add(-time.Minute),
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	stop := startWorker(t, a, "serve", "--worker", "--port", strconv.Itoa(port))
	defer stop()

	// The scheduler fired if a run for that agent landed in the database.
	read, err := a.openStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()

	deadline := time.Now().Add(20 * time.Second)
	var runs []store.Run
	for time.Now().Before(deadline) {
		runs, err = read.ListRuns(store.RunFilter{Agent: "example"})
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(runs) == 0 {
		t.Fatalf("the scheduler never fired in worker mode; stderr=%s", errBuf.String())
	}

	// And nothing is listening: the port this project would serve on is free.
	addr := "127.0.0.1:" + strconv.Itoa(port)
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err == nil {
		conn.Close()
		t.Fatalf("something is listening on %s; --worker must bind no HTTP listener", addr)
	}
	// The port is also still claimable, which is the strongest form of "nothing
	// is bound here".
	probe, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("cannot bind %s while the worker runs, so the worker holds it: %v", addr, err)
	}
	probe.Close()

	if !strings.Contains(errBuf.String(), "no HTTP listener bound") {
		t.Fatalf("the worker should say it serves nothing: %q", errBuf.String())
	}
}

func TestWorkerViaConfigAndEnv(t *testing.T) {
	// The profile is reachable from every layer of the precedence chain.
	cfg, err := Resolve(t.TempDir(), Overrides{Worker: true})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Worker {
		t.Fatal("--worker must set Worker")
	}
	t.Setenv("NEXUS_WORKER", "1")
	cfg, err = Resolve(t.TempDir(), Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Worker {
		t.Fatal("NEXUS_WORKER=1 must set Worker")
	}
}
