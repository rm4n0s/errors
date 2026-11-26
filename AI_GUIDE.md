# github.com/rm4n0s/errors — Guide for AI coding assistants

Read this whole file before writing code that uses this package. It is short on purpose. Every rule below is
there because models have broken it before.

## 1. Mental model

- An error is identified by its **Tag** (a string such as `"UserAlreadyExists"`), not by its message.
  A Tag names one thing a function **can't** do.
- `New`, `NewErr` and `NewErrf` record the **call stack at the line where they are called**.
- `Route()` turns that stack into a path string such as `UserService.CreateUser->UserRepository.Save.UserAlreadyExists`.
- Tests assert **which path** produced the error with `HasRoute(...)`, not only that an error happened.
- Logging it with `log/slog` writes the tag, route, metadata and stack frames. The logged object unmarshals into
  `ErrorJson`, so the failure can be replayed in a test, and the route survives the round trip.

So: **create the error once, where the failure happens, and return it unchanged all the way up.**

## 2. Complete API

```go
import "github.com/rm4n0s/errors"

// Constructors. Each one captures the call stack at the call site.
errors.New(tag, message string, metadata ...any) *Error   // metadata = alternating key, value, key, value...
errors.NewErr(tag string, err error) *Error                // wraps a foreign error; Message = err.Error(); err must NOT be nil
errors.NewErrf(tag, format string, a ...any) *Error        // like fmt.Errorf (supports %w); result is OriginalErr

// Goroutines: call in the parent, run the result in the child (see R7)
errors.Async(fn func() error) func() error                 // an *Error returned by fn gets the parent's route in front
errors.AsyncRecover(fn func() error) func() error          // same, and a panic in fn is returned as an *Error with Tag errors.TagPanic

// Conversion
errors.FromError(err error) (*Error, bool)                 // plain type assertion; does NOT unwrap
errors.All(err error) []*Error                             // every *Error in the tree, through Join and %w; outermost first
errors.FromJson(errj ErrorJson) *Error                     // rebuild from a logged ErrorJson

// Re-exports of the standard library, so you never need to import both packages
errors.Is, errors.As, errors.Unwrap, errors.Join

// Methods on *Error (all setters return the same *Error, so they chain)
(*Error).SetMetadata(kv ...any) *Error       // MERGES into existing metadata; later keys overwrite earlier ones
(*Error).RemoveMetadata(keys ...string) *Error // deletes those keys if present; missing keys are ignored
(*Error).SetMessage(msg string) *Error       // replaces Message
(*Error).Route() string                      // "A->B.C->D.Tag", trimmed at the caller (see section 4)
(*Error).HasRoute(sub string) bool           // substring match against Route()
(*Error).ToJson() *ErrorJson                 // same trimming as Route(); Metadata is a copy
(*Error).StackFrames(all bool) []StackFrame  // innermost first; all=false trims like Route(), all=true also keeps Go runtime frames
(*Error).StackTrace() string                 // full human-readable trace with file:line
(*Error).LogValue() slog.Value               // slog.LogValuer: keys Tag, Message, Route, OriginalErr, Metadata, StackFrames
(*Error).Format(fmt.State, rune)             // %v %s = Message; %+v = Message + "\n" + StackTrace()
(*Error).Is(target error) bool               // true when target is *Error with the same Tag
(*Error).Error() string                      // returns Message
(*Error).Unwrap() error                      // returns OriginalErr

// ErrorJson (what you log and replay)
type ErrorJson struct { Tag, Message, OriginalErr string; Metadata map[string]any; StackFrames []StackFrame }
(*ErrorJson).Route() string
(*ErrorJson).HasRoute(sub string) bool
```

Exported fields of `Error`: `Tag string`, `Message string`, `Metadata map[string]any`, `OriginalErr error`.

## 3. Rules

### R1. `errors.New` takes a tag AND a message. It is not the standard library's `errors.New`.

```go
// WRONG: Tag becomes "user not found" and Message is empty
return errors.New("user not found")

// RIGHT
return errors.New("UserNotFound", "user not found", "userID", id)
```

### R2. Put all metadata in ONE call, as alternating key/value pairs.

```go
// WRONG: verbose, one call per key
return errors.New("InvalidSize", "size out of range").SetMetadata("w", w).SetMetadata("h", h)

// RIGHT
return errors.New("InvalidSize", "size out of range", "w", w, "h", h)
```

`NewErr` and `NewErrf` take no metadata argument, so chain exactly **one** `SetMetadata` call with all the pairs:

```go
return errors.NewErr("DBInsertFailed", err).SetMetadata("table", "users", "email", u.Email)
```

`SetMetadata` merges, so a second call adds keys instead of losing the first ones. Use a later call only when
the data really becomes available later, for example in a different function. Keys must be `string`. A
non-string in a key position is stored under `"arg<index>"`, and a trailing key with no value is stored as
`nil`. Both are bugs.

### R3. When a call returns an error, what you do depends on who returned it.

Every error is tagged exactly once, at the place where it first appears in your code. After that it travels
up as the same value.

| The `err` came from…                                                        | Do this                          |
|-----------------------------------------------------------------------------|----------------------------------|
| A function **in your project** (it already returns an `*errors.Error`)      | `return err`                     |
| **Outside your project**: standard library, database driver, HTTP client, any third-party package | `return errors.NewErr("Tag", err)` |

**Case A: the error comes from your own code. Pass it up untouched.**

```go
func (s *UserService) CreateUser(email string) error {
    if err := s.repo.Save(u); err != nil { // repo is your code, so err is already tagged
        return err
    }
    return nil
}
```

Do **not** do either of these in Case A:

- `return fmt.Errorf("create user: %w", err)` hides the `*Error`, so `errors.FromError(err)` returns
  `ok=false` and tests can no longer read the Tag, Metadata or Route.
- `return errors.NewErr("CreateUserFailed", err)` creates a new error whose Tag is `CreateUserFailed` and
  whose Route starts again from here. The path down to `Save.UserAlreadyExists` disappears from `Route()`.

You don't need to add context by wrapping. The route already shows that `CreateUser` called `Save`.

**Case B: the error comes from outside your project. Tag it here, once.**

```go
row, err := db.QueryRow(...)
if err != nil {
    return errors.NewErr("UserQueryFailed", err).SetMetadata("userID", id)
}
```

`errors.Is(err, sql.ErrNoRows)` still works on the result because `Unwrap` returns the original error.
`NewErr(tag, nil)` panics, so only call it inside `if err != nil`.

When there is no underlying error and your code itself detects the failure, use `New`:

```go
if n > max {
    return errors.New("TooManyItems", "too many items", "count", n, "max", max)
}
```

### R4. Call the constructor in the function that fails, not in a helper.

The route is captured where `New` / `NewErr` / `NewErrf` runs. Every function between that line and the
caller appears in the route.

```go
// WRONG: route becomes "...->Save->newDuplicateErr.UserAlreadyExists"
func newDuplicateErr(email string) *errors.Error {
    return errors.New("UserAlreadyExists", "duplicate email", "email", email)
}

// RIGHT: call errors.New directly inside Save
```

Anonymous functions also appear in the route, as `Outer.func1`. For example, an error created inside a
closure in `Run` gives `Run->Run.func1.Tag`.

### R5. Declare tags as constants next to the code that produces them, and match on tags, not messages.

```go
package repository

const (
    TagUserAlreadyExists = "UserAlreadyExists"
    TagUserNotFound      = "UserNotFound"
)
```

To compare, use either the tag or a sentinel with `errors.Is`. `(*Error).Is` matches by Tag only:

```go
if e, ok := errors.FromError(err); ok && e.Tag == repository.TagUserNotFound { ... }

var ErrUserNotFound = &errors.Error{Tag: repository.TagUserNotFound}
if errors.Is(err, ErrUserNotFound) { ... }
```

Never branch on `err.Error()` or `Message`. Messages are for humans and may change.

Create sentinels with a struct literal as shown above, **never** with `errors.New` at package level. `New`
captures the stack where it runs, so a package-level `var ErrX = errors.New(...)` has the route
`init.Tag`, and every function that returns it reports that same wrong path.

### R6. Import only this package.

It re-exports `Is`, `As`, `Unwrap` and `Join`. If you really need something it does not export (for example
`errors.ErrUnsupported`), import the standard library under an alias: `stdErrors "errors"`.

### R7. Hand work to a goroutine through `errors.Async`.

A goroutine has its own call stack. It starts at the goroutine's function and does not contain the function
that started it, so an error created there has a route with no parent. `errors.Async` fixes this: it records
the call stack where it is called, and puts it in front of the route of any `*Error` the function returns.

```go
func (s *Service) Run() error {
    ch := make(chan error, 1)
    work := errors.Async(func() error { return s.worker() }) // called in the parent
    go func() { ch <- work() }()                             // run in the child
    return <-ch
}
// Route: Service.Run->Service.Run.func1->Service.worker.Tag
```

The route is the same as if `Run` had called the closure directly, so a test does not change when a call
becomes concurrent. The `go` statement, `errgroup`, `sync.WaitGroup` and the Go runtime never appear in it.

- Call `Async` **outside** the goroutine. This is wrong, because it records the child's stack and the parent
  is lost: `go func() { ch <- errors.Async(work)() }()`.
- With `errgroup`, pass the result straight in: `g.Go(errors.Async(func() error { return s.worker() }))`.
- With a worker pool or a queue, call `Async` where the job is **submitted**, and store the returned function
  in the job. The route then starts at the submitter, not at the function that started the pool.
- The function must **return** the error. An error sent on a channel from inside the function does not pass
  through `Async`, so its route starts at the goroutine's own function.
- If the work produces a value, assign it to a variable from inside the closure.
- Work that was handed over may hand more work over. When the inner error returns through both functions, the
  route has both parents. When it does not return through the outer one (it is logged or sent elsewhere), the
  route starts at the function that the outer goroutine ran.
- `Async` replaces the stack of the error it returns. Reading the route of that error on another goroutine at
  the same moment is safe, also when the error was stored or logged before it was returned.
- A panic in a goroutine stops the whole program. Use `errors.AsyncRecover` instead of `errors.Async` when the
  caller must get an error instead. The error has the Tag `errors.TagPanic`, the panic value as its Message
  (and as `OriginalErr` when the value is an error), and a route that ends at the function that panicked:
  `Service.Run->Service.worker->parse.Panic`.
- When several goroutines can fail, collect what they return and combine it with `errors.Join`. The caller
  reads the errors back with `errors.All`, because `FromError` does not look inside a joined error:

  ```go
  func (s *Service) RunAll(ids []int) error {
      errs := make([]error, len(ids)) // one slot per goroutine, so no lock is needed
      var wg sync.WaitGroup
      for i, id := range ids {
          work := errors.Async(func() error { return s.worker(id) })
          wg.Go(func() { errs[i] = work() })
      }
      wg.Wait()
      return errors.Join(errs...) // nil when every slot is nil
  }

  for _, e := range errors.All(err) {
      if !e.HasRoute("Service.RunAll->Service.RunAll.func1->Service.worker.WorkFailed") { ... }
  }
  ```

- An `*Error` is not safe for concurrent use. Do not call `SetMetadata`, `RemoveMetadata` or `SetMessage` on
  an error that another goroutine can still reach, and never on a sentinel.

## 4. Testing error paths (the reason this package exists)

```go
func TestCreateUser_RejectsDuplicateEmail(t *testing.T) {
    svc := service.NewUserService(repository.NewFake(withExistingUser("a@b.c")))

    err := svc.CreateUser("a@b.c")

    appErr, ok := errors.FromError(err)
    if !ok {
        t.Fatalf("expected *errors.Error, got %T: %v", err, err)
    }
    if !appErr.HasRoute("UserService.CreateUser->UserRepository.Save.UserAlreadyExists") {
        t.Errorf("unexpected failure path: %s", appErr.Route())
    }
    if appErr.Metadata["email"] != "a@b.c" {
        t.Errorf("metadata = %v", appErr.Metadata)
    }
}
```

Route format, exactly:

- Frames run from outermost to innermost, joined by `->`.
- A method frame is `StructName.FuncName` (pointer `*` removed). A function frame is `FuncName`.
- **Package names never appear.**
- Frames of the Go runtime (`goexit`, `main`, `gopanic`...) never appear.
- An error returned through `errors.Async` continues with the frames of the function that called `Async`
  (see R7). An error from a goroutine started without `Async` starts at the goroutine's function, for example
  `Run.func1->worker.Tag`.
- The last frame ends with `.` + Tag.
- `Route()`, `HasRoute()`, `ToJson()` and `StackFrames(false)` stop at the function that called them, so in a
  test the route starts just below the test function. If that function is the one that created the error, the
  route is just that one frame: `CreatingFunc.Tag`.
- An error without a captured stack (a sentinel made with a struct literal, or `FromJson` with no
  `StackFrames`) has the route `""`.
- `HasRoute(s)` is a substring check. Pass the path from the entry function you call down to `.Tag`.
  Include the Tag so that the assertion also checks which error happened.
- When an assertion fails, print `appErr.Route()` to see the actual path.

## 5. Logging and replaying

Log with `log/slog` and pass the error as an attribute. Do not call `ToJson` or `json.Marshal` yourself:

```go
logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

if err := svc.CreateUser(email); err != nil {
    logger.Error("create user failed", "err", err)
    return err
}
```

`*Error` implements `slog.LogValuer`, so `"err"` becomes an object with the keys `Tag`, `Message`, `Route`,
`OriginalErr`, `Metadata` and `StackFrames`. The route is trimmed at the function that called the logger.
These keys match `ErrorJson`, so the logged object is replayed like this:

```go
func TestReproduceIssue482(t *testing.T) {
    var entry struct {
        Err errors.ErrorJson `json:"err"`
    }
    if err := json.Unmarshal([]byte(rawLogEntry), &entry); err != nil {
        t.Fatal(err)
    }
    logged := entry.Err
    email, _ := logged.Metadata["email"].(string) // Metadata values are `any`, so assert the type

    err := service.NewUserService(productionLikeRepo).CreateUser(email)

    appErr, ok := errors.FromError(err)
    if !ok || appErr.Tag != logged.Tag || !appErr.HasRoute(logged.Route()) {
        t.Fatalf("not reproduced: want %s, got %v", logged.Route(), err)
    }
}
```

After `json.Unmarshal`, numeric metadata values are `float64`, not `int`. Keep metadata values
JSON-serializable: strings, numbers, bools, or simple structs.

For a quick look while debugging, `fmt.Printf("%+v\n", err)` prints the message and the full stack trace.

## 6. Checklist before you finish

- [ ] Every `errors.New` call has a tag **and** a message.
- [ ] Metadata is passed in one call as `"key", value` pairs, with no chains of `SetMetadata`.
- [ ] Errors from your own project's functions are passed up with `return err`, never wrapped with `fmt.Errorf` or re-tagged with `NewErr`.
- [ ] Errors from outside your project (standard library, drivers, third-party packages) are tagged once, with `NewErr`, where they first appear.
- [ ] Constructors are called inside the failing function, not inside a helper.
- [ ] Tags are constants. Code branches on Tag or `errors.Is`, never on the message.
- [ ] Sentinels are struct literals (`&errors.Error{Tag: ...}`), never package-level `errors.New`.
- [ ] Work handed to a goroutine is wrapped with `errors.Async` or `errors.AsyncRecover`, called outside the goroutine.
- [ ] Errors from several goroutines are combined with `errors.Join` and read back with `errors.All`.
- [ ] Errors are logged with `slog` as `"err", err`, without manual `ToJson`/`json.Marshal`.
- [ ] Each tagged failure has a test that asserts its path with `HasRoute("...->...Tag")`.
