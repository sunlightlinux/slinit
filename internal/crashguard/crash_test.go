package crashguard_test

import (
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	. "github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/crashguard/crashguardtest"
)

type crashCall struct {
	name  string
	value any
	stack string
}

// install sets a handler that reports the crash and then blocks, as the
// real one never returns; and puts everything back afterwards.
func install(t *testing.T) (crashes chan crashCall, logs func() []string) {
	t.Helper()
	crashes = make(chan crashCall, 4)
	var mu sync.Mutex
	var lines []string
	SetHandler(func(name string, v any, st []byte) {
		crashes <- crashCall{name, v, string(st)}
		select {}
	}, func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, format)
	})
	t.Cleanup(Reset)
	return crashes, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), lines...)
	}
}

func wantCrash(t *testing.T, crashes chan crashCall, name string) crashCall {
	t.Helper()
	select {
	case c := <-crashes:
		if c.name != name {
			t.Errorf("handler called for %q, want %q", c.name, name)
		}
		return c
	case <-time.After(5 * time.Second):
		t.Fatalf("handler not called for %q", name)
	}
	return crashCall{}
}

func TestGoPanicReachesHandler(t *testing.T) {
	crashes, _ := install(t)
	Go("worker", func() { panic("boom") })
	c := wantCrash(t, crashes, "worker")
	if c.value != "boom" {
		t.Errorf("value = %v", c.value)
	}
	if !strings.Contains(c.stack, "TestGoPanicReachesHandler") {
		t.Errorf("stack does not show where it panicked:\n%s", c.stack)
	}
}

func TestGoNEvaluatesArgumentsAtTheCall(t *testing.T) {
	got := make(chan int, 1)
	v := 1
	Go1("worker", func(n int) { got <- n }, v)
	v = 2
	if n := <-got; n != 1 {
		t.Errorf("argument = %d, want the value at the call (1)", n)
	}
}

func TestAfterFuncPanicReachesHandler(t *testing.T) {
	crashes, _ := install(t)
	AfterFunc("a timer", time.Millisecond, func() { panic("late") })
	wantCrash(t, crashes, "a timer")
}

// A second panic while the first is being handled must not start a
// second crash path beside it.
func TestOnlyOneCrash(t *testing.T) {
	crashes, _ := install(t)
	Go("first", func() { panic(1) })
	wantCrash(t, crashes, "first")
	Go("second", func() { panic(2) })
	select {
	case c := <-crashes:
		t.Errorf("handler called again, for %q", c.name)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestServingPanicIsRecovered(t *testing.T) {
	for i, what := range []string{"own", "runtime", "sort"} {
		crashes, logs := install(t)
		select {
		case <-crashguardtest.Serve(what, func() bool { return true }):
		case c := <-crashes:
			t.Fatalf("%s: crash path for a panic in the serving code:\n%s", what, c.stack)
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: serving goroutine neither returned nor crashed", what)
		}
		if n := Recovered(); n != uint64(i+1) {
			t.Errorf("%s: Recovered() = %d, want %d", what, n, i+1)
		}
		if l := logs(); len(l) != 1 {
			t.Errorf("%s: %d log lines, want 1: %q", what, len(l), l)
		}
	}
}

// Through another package of the module: its locks and data, not the
// serving code's.
func TestServingPanicInAnotherPackageCrashes(t *testing.T) {
	// "deep": the stack walk read 128 frames, and a panic at the bottom
	// of a longer recursion in the other package showed none of the
	// serving code at all - and was recovered.
	for what, frame := range map[string]string{"other": "other.Call", "deep": "other.Deep", "generic": "other.Gen"} {
		crashes, logs := install(t)
		select {
		case c := <-crashes:
			if !strings.Contains(c.name, frame) {
				t.Errorf("%s: name %q does not say which frame", what, c.name)
			}
		case <-crashguardtest.Serve(what, func() bool { return true }):
			t.Errorf("%s: recovered a panic that passed through another package", what)
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: neither", what)
		}
		if Recovered() != 0 || len(logs()) != 0 {
			t.Errorf("%s: counted or logged as recovered", what)
		}
		Reset()
	}
}

func TestServingPanicWithALockLeftHeldCrashes(t *testing.T) {
	crashes, _ := install(t)
	select {
	case c := <-crashes:
		if !strings.Contains(c.name, "left a lock held") {
			t.Errorf("name = %q", c.name)
		}
	case <-crashguardtest.Serve("own", func() bool { return false }):
		t.Fatal("recovered with a lock left held")
	case <-time.After(5 * time.Second):
		t.Fatal("neither")
	}
}

// A client can repeat a panicking request as fast as it connects.
func TestRecoveredPanicsAreRateLimited(t *testing.T) {
	_, logs := install(t)
	clock := time.Unix(1000, 0)
	SetNow(func() time.Time { return clock })
	for i := 0; i < 50; i++ {
		<-crashguardtest.Serve("own", nil)
	}
	if n := len(logs()); n != LogBurst {
		t.Fatalf("%d lines for 50 panics, want %d", n, LogBurst)
	}
	if Recovered() != 50 {
		t.Errorf("Recovered() = %d, want 50: the count is not rate-limited", Recovered())
	}
	clock = clock.Add(LogWindow)
	<-crashguardtest.Serve("own", nil)
	l := logs()
	if len(l) != LogBurst+2 {
		t.Fatalf("%d lines after the window, want %d (one panic and the summary)", len(l), LogBurst+2)
	}
	if !strings.Contains(strings.Join(l[LogBurst:], "\n"), "more recovered panic") {
		t.Errorf("no summary of the suppressed ones: %q", l[LogBurst:])
	}
}

func TestStackIsBounded(t *testing.T) {
	var deep func(n int) []byte
	deep = func(n int) []byte {
		if n == 0 {
			return Stack()
		}
		return deep(n - 1)
	}
	if st := deep(2000); len(st) > MaxStack {
		t.Errorf("stack of %d bytes, limit %d", len(st), MaxStack)
	}
}

// Without a handler — everything that is not PID 1 — nothing is
// recovered: the process dies of the panic with its stack, so a test or
// a tool cannot carry on past one.
func TestWithoutHandlerPanicsPropagate(t *testing.T) {
	if mode := os.Getenv("CRASHGUARD_TEST_PANIC"); mode != "" {
		switch mode {
		case "go":
			Go("worker", func() { panic("unrecovered worker") })
		case "timer":
			AfterFunc("timer", 0, func() { panic("unrecovered timer") })
		case "serving":
			crashguardtest.Serve("own", nil)
		}
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	for _, mode := range []string{"go", "timer", "serving"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestWithoutHandlerPanicsPropagate$")
		cmd.Env = append(os.Environ(), "CRASHGUARD_TEST_PANIC="+mode)
		out, err := cmd.CombinedOutput()
		ee, ok := err.(*exec.ExitError)
		if !ok || ee.ExitCode() != 2 {
			t.Errorf("%s: exit = %v, want status 2", mode, err)
		}
		if !strings.Contains(string(out), "panic: ") || !strings.Contains(string(out), "goroutine ") {
			t.Errorf("%s: no panic with a stack in the output:\n%s", mode, out)
		}
	}
}
