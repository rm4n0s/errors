package errors

import (
	"fmt"
	"runtime"
	"slices"
)

// TagPanic is the Tag of the error that AsyncRecover returns for a panic.
const TagPanic = "Panic"

// Async carries the route across a goroutine boundary. Call it in the goroutine
// that hands the work off, and run the returned function in any goroutine:
//
//	work := errors.Async(func() error { return s.save(u) })
//	go func() { ch <- work() }() // or g.Go(work) with errgroup
//
// An *Error created while fn runs and returned by it gets the call stack of the
// Async call in place of the stack of the goroutine that ran it, so its route
// reads as if fn had been called directly where Async was called.
func Async(fn func() error) func() error {
	return handOff(fn, false)
}

// AsyncRecover is Async that also recovers a panic in fn and returns it as an
// *Error with the Tag TagPanic. Its route ends at the function that panicked.
// The message is the panic value, and when that value is an error it becomes
// OriginalErr.
func AsyncRecover(fn func() error) func() error {
	return handOff(fn, true)
}

// handOff is never inlined, so that the function it returns keeps a name of
// this package, which routes recognize (see stackFrames).
//
//go:noinline
func handOff(fn func() error, recoverPanic bool) func() error {
	parent := make([]uintptr, maxFrames)
	// skip: 0=Callers, 1=handOff, 2=Async or AsyncRecover, 3=their caller
	parent = parent[:runtime.Callers(3, parent)]

	return func() error {
		var err error
		wrappers := 1 // frames of this package between fn and whoever runs this function
		if recoverPanic {
			err = guard(fn)
			wrappers = 2
		} else {
			err = fn()
		}
		if err == nil {
			return nil
		}
		above := make([]uintptr, maxFrames)
		// skip: 0=Callers, 1=this function, 2=whoever runs it
		above = above[:runtime.Callers(2, above)]
		reparent(err, above, parent, wrappers)
		return err
	}
}

// guard runs fn and turns a panic into an *Error.
func guard(fn func() error) (err error) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		pcs := make([]uintptr, maxFrames)
		// skip: 0=Callers, 1=this function. The stack starts with the runtime's
		// panic frames, which routes leave out, followed by the function that
		// panicked.
		n := runtime.Callers(2, pcs)
		e := &Error{Tag: TagPanic, Message: fmt.Sprint(r), pcs: pcs[:n]}
		if cause, ok := r.(error); ok {
			e.OriginalErr = cause
		}
		err = e
	}()
	return fn()
}

// reparent replaces, in every *Error of the tree that was created below the
// Async wrapper whose callers are above, the wrapper frames and everything
// above them with parent. The error may already be shared with other
// goroutines, so its stack is replaced as a whole, under stackMu, and never
// changed in place: when two wrappers get the same error, the first one wins
// and the second no longer matches.
func reparent(err error, above, parent []uintptr, wrappers int) {
	for _, e := range All(err) {
		stackMu.Lock()
		// The stack ends with the same callers only when the error was created
		// inside this wrapper call. The frames just below them are the wrapper's.
		cut := len(e.pcs) - len(above) - wrappers
		if cut > 0 && slices.Equal(e.pcs[cut+wrappers:], above) {
			e.pcs = append(e.pcs[:cut:cut], parent...)
		}
		stackMu.Unlock()
	}
}
