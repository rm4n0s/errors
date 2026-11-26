package tests

import (
	stdErrors "errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/rm4n0s/errors"
)

type asyncService struct{}

func (s *asyncService) worker(id int) error {
	return errors.New("WorkFailed", "work failed", "id", id)
}

func (s *asyncService) step() error {
	return s.worker(0)
}

func (s *asyncService) runSync() error {
	return func() error { return s.worker(1) }()
}

func (s *asyncService) runChannel() error {
	ch := make(chan error, 1)
	work := errors.Async(func() error { return s.worker(1) })
	go func() { ch <- work() }()
	return <-ch
}

func (s *asyncService) runMethodValue() error {
	ch := make(chan error, 1)
	work := errors.Async(s.step)
	go func() { ch <- work() }()
	return <-ch
}

func (s *asyncService) runWaitGroup() error {
	var wg sync.WaitGroup
	var err error
	work := errors.Async(func() error { return s.worker(1) })
	wg.Go(func() { err = work() })
	wg.Wait()
	return err
}

func (s *asyncService) runNested() error {
	ch := make(chan error, 1)
	work := errors.Async(s.runChannel)
	go func() { ch <- work() }()
	return <-ch
}

func (s *asyncService) runSameGoroutine() error {
	return errors.Async(func() error { return s.worker(1) })()
}

func (s *asyncService) runWithoutAsync() error {
	ch := make(chan error, 1)
	go func() { ch <- s.worker(1) }()
	return <-ch
}

type asyncJob struct {
	run func() error
	res chan error
}

func asyncPool(jobs chan asyncJob) {
	for j := range jobs {
		j.res <- j.run()
	}
}

func (s *asyncService) submit(jobs chan asyncJob) error {
	j := asyncJob{run: errors.Async(func() error { return s.worker(1) }), res: make(chan error, 1)}
	jobs <- j
	return <-j.res
}

func TestAsync_Routes(t *testing.T) {
	s := &asyncService{}
	jobs := make(chan asyncJob)
	go asyncPool(jobs)
	defer close(jobs)

	tests := []struct {
		name string
		err  error
		want string
	}{
		{"channel", s.runChannel(),
			"asyncService.runChannel->asyncService.runChannel.func1->asyncService.worker.WorkFailed"},
		{"method value", s.runMethodValue(),
			"asyncService.runMethodValue->asyncService.step->asyncService.worker.WorkFailed"},
		{"WaitGroup.Go", s.runWaitGroup(),
			"asyncService.runWaitGroup->asyncService.runWaitGroup.func1->asyncService.worker.WorkFailed"},
		{"nested goroutines", s.runNested(),
			"asyncService.runNested->asyncService.runChannel->asyncService.runChannel.func1->asyncService.worker.WorkFailed"},
		{"worker pool", s.submit(jobs),
			"asyncService.submit->asyncService.submit.func1->asyncService.worker.WorkFailed"},
		{"same goroutine", s.runSameGoroutine(),
			"asyncService.runSameGoroutine->asyncService.runSameGoroutine.func1->asyncService.worker.WorkFailed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, ok := errors.FromError(tt.err)
			if !ok {
				t.Fatalf("expected *errors.Error, got %T: %v", tt.err, tt.err)
			}
			// Route() is called from a subtest closure that is not on the
			// error's stack, so nothing is trimmed: compare the tail.
			if got := e.Route(); !strings.HasSuffix(got, "->"+tt.want) {
				t.Errorf("Route() = %q, want it to end with %q", got, tt.want)
			}
		})
	}
}

func TestAsync_RouteIsTrimmedAtCaller(t *testing.T) {
	s := &asyncService{}
	e, _ := errors.FromError(s.runChannel())

	want := "asyncService.runChannel->asyncService.runChannel.func1->asyncService.worker.WorkFailed"
	if got := e.Route(); got != want {
		t.Errorf("Route() = %q, want %q", got, want)
	}
	if !e.HasRoute(want) {
		t.Errorf("HasRoute(%q) = false, want true", want)
	}
}

func TestAsync_SameShapeAsSynchronousCall(t *testing.T) {
	s := &asyncService{}
	syncErr, _ := errors.FromError(s.runSync())
	asyncErr, _ := errors.FromError(s.runChannel())

	syncRoute := strings.ReplaceAll(syncErr.Route(), "runSync", "run")
	asyncRoute := strings.ReplaceAll(asyncErr.Route(), "runChannel", "run")
	if syncRoute != asyncRoute {
		t.Errorf("sync route %q and async route %q differ in shape", syncRoute, asyncRoute)
	}
}

func TestAsync_StackTraceShowsParent(t *testing.T) {
	s := &asyncService{}
	e, _ := errors.FromError(s.runWaitGroup())

	trace := e.StackTrace()
	if !strings.Contains(trace, "TestAsync_StackTraceShowsParent") {
		t.Errorf("StackTrace() = %q, want it to contain the parent's stack", trace)
	}
	if strings.Contains(trace, "errors.Async") || strings.Contains(trace, "sync.(*WaitGroup)") {
		t.Errorf("StackTrace() = %q, want the wrapper and the launcher cut out", trace)
	}
}

func TestAsync_NilAndForeignErrorsPassThrough(t *testing.T) {
	if err := errors.Async(func() error { return nil })(); err != nil {
		t.Errorf("Async(nil)() = %v, want nil", err)
	}

	foreign := stdErrors.New("foreign")
	if err := errors.Async(func() error { return foreign })(); err != foreign {
		t.Errorf("Async(foreign)() = %v, want the same error", err)
	}
}

func TestAsync_ErrorCreatedOutsideIsUntouched(t *testing.T) {
	s := &asyncService{}
	existing, _ := errors.FromError(s.step())
	before := existing.Route()

	ch := make(chan error, 1)
	work := errors.Async(func() error { return existing })
	go func() { ch <- work() }()
	<-ch

	if got := existing.Route(); got != before {
		t.Errorf("Route() = %q after passing through Async, want %q", got, before)
	}
}

func TestAsync_WrappedAndJoinedErrors(t *testing.T) {
	s := &asyncService{}
	ch := make(chan error, 1)
	work := errors.Async(func() error {
		return stdErrors.Join(fmt.Errorf("context: %w", s.worker(1)), s.worker(2))
	})
	go func() { ch <- work() }()

	joined, ok := (<-ch).(interface{ Unwrap() []error })
	if !ok {
		t.Fatal("expected a joined error")
	}
	want := "TestAsync_WrappedAndJoinedErrors.func1->asyncService.worker.WorkFailed"
	for i, err := range joined.Unwrap() {
		var e *errors.Error
		if !errors.As(err, &e) {
			t.Fatalf("error %d: expected *errors.Error in chain, got %T", i, err)
		}
		if got := e.Route(); got != want {
			t.Errorf("error %d: Route() = %q, want %q", i, got, want)
		}
	}
}

func TestRoute_GoroutineWithoutAsyncHasNoRuntimeFrames(t *testing.T) {
	s := &asyncService{}
	e, _ := errors.FromError(s.runWithoutAsync())

	want := "asyncService.runWithoutAsync.func1->asyncService.worker.WorkFailed"
	if got := e.Route(); got != want {
		t.Errorf("Route() = %q, want %q", got, want)
	}
	all := e.StackFrames(true)
	if last := all[len(all)-1]; last.PackageName != "runtime" || last.FuncName != "goexit" {
		t.Errorf("StackFrames(true) ends with %+v, want runtime.goexit kept", last)
	}
}

func asyncBoom() {
	var m map[string]int
	m["x"] = 1
}

func runRecovered() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.New("Panic", fmt.Sprint(r))
		}
	}()
	asyncBoom()
	return nil
}

func TestRoute_RecoveredPanicHasNoRuntimeFrames(t *testing.T) {
	e, _ := errors.FromError(runRecovered())

	want := "runRecovered->asyncBoom->runRecovered.func1.Panic"
	if got := e.Route(); got != want {
		t.Errorf("Route() = %q, want %q", got, want)
	}
}

// ---------------------------------------------------------------------
// AsyncRecover
// ---------------------------------------------------------------------

func (s *asyncService) explode() error {
	asyncBoom()
	return nil
}

func (s *asyncService) runRecover(fn func() error) error {
	ch := make(chan error, 1)
	work := errors.AsyncRecover(fn)
	go func() { ch <- work() }()
	return <-ch
}

func TestAsyncRecover_PanicBecomesError(t *testing.T) {
	s := &asyncService{}
	err := s.runRecover(s.explode)

	e, ok := errors.FromError(err)
	if !ok {
		t.Fatalf("expected *errors.Error, got %T: %v", err, err)
	}
	if e.Tag != errors.TagPanic {
		t.Errorf("Tag = %q, want %q", e.Tag, errors.TagPanic)
	}
	if !strings.Contains(e.Message, "nil map") {
		t.Errorf("Message = %q, want the panic value", e.Message)
	}
	want := "asyncService.runRecover->asyncService.explode->asyncBoom.Panic"
	if got := e.Route(); got != want {
		t.Errorf("Route() = %q, want %q", got, want)
	}
	var runtimeErr interface{ RuntimeError() }
	if !errors.As(err, &runtimeErr) {
		t.Error("As(runtime.Error) = false, want the panic value kept as OriginalErr")
	}
	if trace := e.StackTrace(); !strings.HasPrefix(trace, "runtime.") || strings.Contains(trace, "rm4n0s/errors.") {
		t.Errorf("StackTrace() = %q, want it to start at the runtime's panic and hide this package", trace)
	}
}

func TestAsyncRecover_PanicWithNonErrorValue(t *testing.T) {
	s := &asyncService{}
	e, _ := errors.FromError(s.runRecover(func() error { panic("boom") }))

	if e.Tag != errors.TagPanic || e.Message != "boom" || e.OriginalErr != nil {
		t.Errorf("got Tag=%q Message=%q OriginalErr=%v", e.Tag, e.Message, e.OriginalErr)
	}
	want := "asyncService.runRecover->TestAsyncRecover_PanicWithNonErrorValue.func1.Panic"
	if got := e.Route(); got != want {
		t.Errorf("Route() = %q, want %q", got, want)
	}
}

func TestAsyncRecover_ReturnedErrorKeepsItsRoute(t *testing.T) {
	s := &asyncService{}
	e, _ := errors.FromError(s.runRecover(s.step))

	want := "asyncService.runRecover->asyncService.step->asyncService.worker.WorkFailed"
	if got := e.Route(); got != want {
		t.Errorf("Route() = %q, want %q", got, want)
	}
	if err := s.runRecover(func() error { return nil }); err != nil {
		t.Errorf("AsyncRecover(nil)() = %v, want nil", err)
	}
}

func TestAsync_DoesNotRecover(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Async swallowed the panic, want it to propagate")
		}
	}()
	errors.Async(func() error { panic("boom") })()
}

// ---------------------------------------------------------------------
// All / Join
// ---------------------------------------------------------------------

func (s *asyncService) runFanOut(n int) error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		work := errors.Async(func() error { return s.worker(i) })
		wg.Go(func() { errs[i] = work() })
	}
	wg.Wait()
	return errors.Join(errs...)
}

func TestAll_FanOutWithJoin(t *testing.T) {
	s := &asyncService{}
	all := errors.All(s.runFanOut(3))

	if len(all) != 3 {
		t.Fatalf("All() returned %d errors, want 3", len(all))
	}
	want := "asyncService.runFanOut->asyncService.runFanOut.func1->asyncService.worker.WorkFailed"
	for i, e := range all {
		if got := e.Route(); got != want {
			t.Errorf("error %d: Route() = %q, want %q", i, got, want)
		}
		if e.Metadata["id"] != i {
			t.Errorf("error %d: Metadata = %v, want id %d", i, e.Metadata, i)
		}
	}
}

func TestAll_WalksTheWholeTree(t *testing.T) {
	a := errors.New("A", "a")
	b := errors.New("B", "b")
	c := errors.NewErr("C", fmt.Errorf("context: %w", b))
	tree := errors.Join(fmt.Errorf("wrapped: %w", a), stdErrors.New("foreign"), c, a)

	all := errors.All(tree)
	if len(all) != 3 || all[0] != a || all[1] != c || all[2] != b {
		t.Errorf("All() = %v, want [a c b] with the duplicate a left out", all)
	}
}

func TestAll_NilAndForeign(t *testing.T) {
	if got := errors.All(nil); len(got) != 0 {
		t.Errorf("All(nil) = %v, want empty", got)
	}
	if got := errors.All(stdErrors.New("foreign")); len(got) != 0 {
		t.Errorf("All(foreign) = %v, want empty", got)
	}
	var typedNil *errors.Error
	if got := errors.All(typedNil); len(got) != 0 {
		t.Errorf("All(typed nil) = %v, want empty", got)
	}
}

// ---------------------------------------------------------------------
// Async: an error that does not come back through the wrapper, and an
// error that several goroutines hold
// ---------------------------------------------------------------------

// runOutlived hands work to a goroutine, and that work hands more work to a
// second goroutine whose error is given to out, not returned to the first.
func (s *asyncService) runOutlived(out chan error) error {
	ch := make(chan error, 1)
	outer := errors.Async(func() error {
		inner := errors.Async(func() error { return s.worker(1) })
		go func() { out <- inner() }()
		return nil
	})
	go func() { ch <- outer() }()
	return <-ch
}

func TestAsync_ErrorThatOutlivesTheOuterWorkStopsAtItsWrapper(t *testing.T) {
	s := &asyncService{}
	out := make(chan error, 1)
	if err := s.runOutlived(out); err != nil {
		t.Fatalf("runOutlived() = %v, want nil", err)
	}
	e, _ := errors.FromError(<-out)

	// The inner hand-off is in the route. The outer one is not, because the
	// error never returned through it: the route starts at the function of
	// the first goroutine, with no frame of this package or of the runtime.
	want := "asyncService.runOutlived.func1->asyncService.runOutlived.func1.1->asyncService.worker.WorkFailed"
	if got := e.Route(); got != want {
		t.Errorf("Route() = %q, want %q", got, want)
	}
	if trace := e.StackTrace(); !strings.Contains(trace, "errors.handOff") {
		t.Errorf("StackTrace() = %q, want the full stack, with the wrapper", trace)
	}
}

func TestAsync_SharedErrorIsSafeForConcurrentReaders(t *testing.T) {
	s := &asyncService{}
	shared := make(chan error, 1)

	// One goroutine creates the error and gives it away before returning it.
	work := errors.Async(func() error {
		err := s.worker(1)
		shared <- err
		return err
	})
	done := make(chan error, 1)
	go func() { done <- work() }()

	// Another goroutine reads its route while Async replaces its stack.
	e, _ := errors.FromError(<-shared)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 200 {
				_ = e.Route()
				_ = e.StackTrace()
				_ = e.ToJson()
			}
		})
	}
	<-done
	wg.Wait()

	want := "TestAsync_SharedErrorIsSafeForConcurrentReaders.func1->asyncService.worker.WorkFailed"
	if got := e.Route(); got != want {
		t.Errorf("Route() = %q, want %q", got, want)
	}
}

// sameSite runs a wrapper that returns the one stored error, from one call
// site, on several goroutines at once.
func sameSite(stored error, n int) {
	var wg sync.WaitGroup
	for range n {
		work := errors.Async(func() error { return stored })
		wg.Go(func() { _ = work() })
	}
	wg.Wait()
}

func TestAsync_OneStoredErrorReturnedToSeveralGoroutines(t *testing.T) {
	s := &asyncService{}
	stored := s.step()
	e, _ := errors.FromError(stored)
	before := e.Route()

	sameSite(stored, 8)

	if got := e.Route(); got != before {
		t.Errorf("Route() = %q after passing through Async on 8 goroutines, want %q", got, before)
	}
}
