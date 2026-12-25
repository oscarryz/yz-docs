---
type: impl
generated: { by: "oscarryz", at: 2026-06-05T23:56:26+02:00 }
---
#impl
Completed tickets. Ticket numbers are permanent.

---

### [x] YZC-0126 — Constructor call at the start of a statement fails to parse in a type's methods ✓

  **Closed 2026-12-25.** The full write-up is in [tickets/YZC-0126.md](tickets/YZC-0126.md).
  Golden test: `127_constructor_call_in_type_method`.

### [x] YZC-0122 — Same-named file-wrapper boc in signature form fails at `go build` ✓

  **Closed 2026-10-30.** Fixed in `06b46e0`; the full write-up is in
  [tickets/YZC-0122.md](tickets/YZC-0122.md). Regression test: `examples/file_wrapper_sig_form`.

### [x] YZC-0084 — Generic instantiation alias: `StringList : List(String)` ✓

  **Closed 2026-10-30.** Shipped in `3d68bc6` (2026-06-01) but never marked closed. Checked at
  `ccebf83` with a user-defined generic: `StringBox : Box(String)` plus `StringBox(value: "hello")`
  compiled, ran, and the result's field and method both worked through `yzc run`.

  - Emission: a Go alias, `type StringBox = Box[std.String]`. The decision is recorded only in the
    commit message.
  - Golden test: `89_generic_inst_alias`.

  **Known gap, outside this ticket:** the alias's arguments are not checked against the instantiated
  type. `StringBox(1)` passes sema and fails at `go build` with `cannot use std.NewInt(1) ... as
  rt.String value in argument to NewBox[std.String]`. A built-in generic `List` alias was not tried.

### [x] YZC-0095 — Phase 7: dethunkification — scalar-intrinsic lazy types, eliminate ThunkX wrappers ✓

  **Closed 2026-10-30.** Shipped in `2c4461c`, `c2e4b45` and `ccc752a` (2026-06-07) but never
  marked closed. Checked at `ccebf83`: `LazyX` constructors are in `runtime/rt/types.go`,
  `thunk_scalars.go` is gone, and the ThunkX types, `WrapXThunk` constructors, T-variant methods
  and ThunkX lowering helpers have no remaining code references. One difference from the plan
  below: `isBocMethodCall` stayed in `lower.go`, where it still identifies boc-returning calls.

  #### Context

  YZC-0094 Phases 1–6 introduced `ThunkX` wrapper types (`ThunkString`, `ThunkBool`, etc.)
  and `WrapXThunk` constructors so boc call results could chain through method calls lazily.
  Phase 6 added 33 T-variant methods (`EqeqT`, `PlusT`, …) for both-sides-lazy binary ops.

  Commit `64ea0ea` (Phase E.2, pre-YZC-0094) tried an alternative — embedding lazy state
  directly in scalar types — but was reverted due to an unrelated design confusion, not
  because the approach was wrong.

  #### Goal

  Public boc methods return the scalar type directly (`std.String`, `std.Int`, etc.) with
  lazy state carried internally. The `*Thunk[T]` is hidden inside the scalar; callers never
  see or wrap it. `ThunkX` wrapper types, `WrapXThunk` constructors, and T-variant methods
  are eliminated from the runtime and the lowerer.

  #### Target generated code

  ```go
  // was: func (self *_greeterBoc) Greet() *std.Thunk[std.String]
  func (self *_greeterBoc) Greet() std.String {
      return std.LazyString(std.Schedule(&self.Cown, func() std.String {
          return self.greet()
      }))
  }

  // binary op: Greet().Eqeq(NewString("hello")) — no wrapping, no T-variant
  // result is std.Bool (lazy), passed to Bool.Qm
  ```

  #### What is eliminated

  - `ThunkString`, `ThunkInt`, `ThunkBool`, `ThunkDecimal`, `ThunkUnit`, `ThunkRange`
  - `WrapStringThunk`, `WrapIntThunk`, `WrapBoolThunk`, `WrapDecimalThunk`, `WrapUnitThunk`, `WrapRangeThunk`
  - All 33 T-variant methods (`EqeqT`, `PlusT`, `AmpampT`, …)
  - `isBocMethodCall`, `isThunkXExpr`, `thunkWrapFuncFor`, `lowerThunkConditional`,
    `bocBranchAsClosure` from `lower.go`
  - Special-case WrapXThunk emission in `lowerExpr/BinaryExpr`

  #### What stays / changes

  - **`LazyX` constructors** added to each scalar type in `types.go` (as in `64ea0ea`).
  - **`Bool.Qm(trueCase, falseCase func() any) any`** — the `?` operator as a method on
    `Bool` directly (replaces `ThunkBool.Qm`). Forces `self`, picks branch, returns result.
    Return type is `any`; the lowerer knows the concrete type statically and casts if needed.
  - **BocGroup interaction**: unchanged — `_bg0.Add(func() { result.Force() })` where
    `result` is the `*Thunk[Unit]` backing the lazy Unit returned by `Qm`. Or the BocGroup
    switches to a `Waitable` interface and calls `Await()` on the scalar.
  - **Conditional lowering**: `isThunkXConditional` check disappears — `Bool` is always
    `Bool` (lazy or not), so the lowerer uses `if/else` for statement position and
    `Bool.Qm(closures)` for expression position, unconditionally.
  - **User-defined types**: not affected. Struct boc types (`*_personBoc`) still return
    `*Thunk[Person]` from public methods; forcing is explicit. This ticket covers the 5
    built-in scalar types only.

  #### Implementation steps

  1. `runtime/rt/types.go`: add `*lazyX` structs and `LazyX(th *Thunk[X]) X` constructors
     for String, Int, Bool, Decimal, Unit. Add `Bool.Qm`.
  2. `runtime/rt/thunk_scalars.go`: delete entire file (ThunkX types).
  3. `internal/codegen/codegen.go`: `emitMethodDecl` wraps scalar return with `LazyX`.
  4. `internal/ir/lower.go`: remove ThunkX detection paths; `lowerExpr/BinaryExpr` no
     longer wraps or T-variants; `lowerConditional` unconditionally uses `if/else` or Qm.
  5. Regenerate all golden files.

  #### Scope note

  This covers only the 5 built-in scalar types. Full propagation through user-defined type
  methods remains deferred to YZC-0031 (scalar types in Yz source).
### [x] YZC-0094 — Fully lazy thunk model: propagate thunks through all expressions, force only at BocGroup boundary ✓

  **Closed 2026-10-30.** Shipped in phases through `0110ece`...`e8bc4e4` (2026-06-06), then
  finished by YZC-0095's lazy scalars in `c2e4b45`, but never marked closed. Checked at `ccebf83`:
  `BocGroup` holds a `pending []func()` list with no `sync.WaitGroup`, `GoWait`/`GoStore` are gone,
  and `greet() == "hi" ? ...`, arithmetic on a boc result, and interpolation of a boc result all
  ran correctly through `yzc run`. The target model below was reached through lazy scalars rather
  than `*Thunk[T]` forwarding, so read it as the design history.

  #### History

  - **Phase E.2** (commit `64ea0ea`): tried putting laziness *inside* scalar
    types — `Int`, `String`, etc. got optional lazy fields; boc calls returned
    the scalar type directly. `GoWait` replaced `Go+Force`.
  - **Phase E.3** (commit `fc0989a`): reverted. Scalars are plain again; all
    boc methods return `*Thunk[T]`. Added `GoStore[T]` for typed-decl boc
    calls. `thunkVars` / auto-forcing re-introduced.

  Neither phase reached the correct model because bigger tickets were in the
  way. The backlog is now clear enough to revisit.

  #### Target model

  Every boc call returns a `*Thunk[T]`. **Thunks are never forced eagerly.**
  Instead they propagate through all expressions and are forced only when the
  boc body's BocGroup resolves them at the end:

  ```yz
  g : greet()           // Thunk[String]  — goroutine launched
  w : world.say()       // Thunk[String]  — goroutine launched, both concurrent

  g == "hi from greet"    // Thunk[Bool]  — no goroutine, cold chain
  ? { print("ok") }, {}  // Thunk[Unit]  — still lazy

  w == "hello from world"
  ? { print("ok") }, {}  // Thunk[Unit]
  ```

  Main's BocGroup forces every statement-level `Thunk[Unit]` at the bottom.
  Forcing cascades inward (pull-based): `Thunk[Unit]` → forces `Thunk[Bool]`
  → forces `Thunk[String]` → goroutine completes.

  BocGroup is **necessary**: Go kills un-waited goroutines when `main()`
  returns, so structured concurrency must always wait at the end of each boc.

  #### Why `==`, `?`, etc. produce thunks

  In Yz, `==` and `?` are ordinary method calls, not operators with special
  compiler rules. Consistency requires they behave the same regardless of
  whether their arguments are concrete values or thunks. Therefore:

  - `Thunk[String].Eqeq(String)` → `Thunk[Bool]`
  - `Thunk[Bool].Qm(Thunk[Unit], Thunk[Unit])` → `Thunk[Unit]`

  This is implemented by making `Thunk[T]` forward all of `T`'s methods,
  returning `Thunk[ReturnType]` rather than `ReturnType`.

  Variables and inline calls are identical — `g == "hi"` and `greet() == "hi"`
  both produce `Thunk[Bool]` with no forcing difference.

  #### Waiting IS forcing — BocGroup simplification

  Today `GoWait` spawns a *meta-goroutine* that calls `.Force()` on a thunk
  and signals `sync.WaitGroup`. This is a two-layer design: boc goroutine +
  meta-goroutine just to do the force.

  In the fully lazy model this collapses. The boc goroutines launched by
  `Schedule` are already running concurrently. Forcing their thunks
  *sequentially* loses nothing — by the time we force thunk 2, goroutine 2 is
  already running (or done). Total wait time is still the slowest goroutine,
  same as a WaitGroup.

  Therefore `BocGroup` becomes:

  ```go
  type BocGroup struct{ thunks []Forceable }

  func (g *BocGroup) Add(th Forceable)  { g.thunks = append(g.thunks, th) }
  func (g *BocGroup) Wait() {
      for _, th := range g.thunks { th.Force() }
  }
  ```

  - No `sync.WaitGroup`
  - No `GoWait` (meta-goroutine eliminated)
  - No `GoStore` (`g : greet()` holds `*Thunk[String]`, not a concrete value)
  - `Wait()` IS the forcing mechanism — waiting and forcing are the same act

  #### Note on "truly lazy"

  `Thunk[T]` already supports both forms (see `thunk.go`):

  - `Go[T](fn)` — hot thunk: goroutine launched immediately, result cached
    when the goroutine completes.
  - `NewThunk[T](fn)` — cold thunk: no goroutine, `fn` runs in the caller's
    goroutine the first time `Force()` is called, result cached via `sync.Once`.

  Forwarding methods on `Thunk[T]` are therefore trivial cold thunks:

  ```go
  func (th *Thunk[String]) Eqeq(other String) *Thunk[Bool] {
      return NewThunk(func() Bool { return th.Force().Eqeq(other) })
  }
  ```

  The goroutines are genuinely concurrent — `Force()` on a hot thunk blocks
  until the goroutine completes. The current overhead is the meta-goroutines
  spawned by `GoStore` to force hot thunks — those are eliminated here.

  #### Implementation plan

  **Phase 1 — Runtime (`runtime/rt/`)** ✓ DONE

  - [x] `thunk.go`: no changes needed; `NewThunk` and `Go` are already correct.
  - [x] `core.go`:
    - [x] Replace `BocGroup.sync.WaitGroup` with `[]func()` (slice of force closures).
    - [x] `BocGroup.Add(fn func())` — append closure to pending list.
    - [x] `BocGroup.Wait()` — iterate and call each closure. No WaitGroup.
    - [x] `GoWait`, `GoStore`, `GoStoreAny` kept temporarily (marked with
      TODO comments); **must be deleted as the final step of Phase 3** once
      codegen no longer emits them.
  - [x] `thunk_scalars.go` (new file — per scalar: `String`, `Int`, `Bool`, `Decimal`, `Unit`):
    - [x] Go generics do not allow type-specific methods on `*Thunk[T]`, so
      each scalar gets a concrete wrapper: `ThunkString`, `ThunkInt`,
      `ThunkDecimal`, `ThunkBool`, `ThunkUnit`, `ThunkRange`.
    - [x] Each wrapper exposes forwarding methods that return new cold thunks.
    - [x] Example: `ThunkString.Eqeq(String) ThunkBool`, `ThunkBool.Qm(...)`,
      `ThunkInt.Plus(Int) ThunkInt`.
    - [x] Constructors: `GoStringThunk(fn)` (hot), `NewStringThunk(fn)` (cold).

  **Phase 2+3 — IR + Codegen** ✓ DONE

  - [x] `ir.go`: SpawnExpr simplified — `Body []Stmt` removed, `Thunk Expr`
    added. `StoreAnyType` retained for one path-dependent test case.
  - [x] `lower.go`: all 12 SpawnExpr construction sites updated to use
    `Thunk:` field. Variable type stays concrete (`var n T`) for now —
    full type change to `*Thunk[T]` deferred (no existing tests trigger it).
    Note: `thunkVars` and `lowerExprForced` removal deferred because
    concrete-variable use sites (argument passing, string interpolation) still
    need forcing; removing those requires the ThunkX codegen path (future work).
  - [x] `codegen.go`:
    - `spawnForceInner` removed.
    - `emitSpawnStmt` added: always hoists thunk to `_thN` var (goroutine
      starts at registration time, not deferred to Wait), then emits Add closure.
    - `emitImmediateBody` updated to use `Thunk` field directly, preserving
      `StoreVar` in closures.
    - `thunkCount *int` added to generator (shared across sub-generators).
    - `collectUsedExpr` updated for new SpawnExpr shape.
  - [x] `GoStore`/`GoWait`/`GoStoreAny` removed from runtime (no longer emitted).

  **Phase 4 — Golden files** ✓ DONE

  - [x] 43 golden `.go` files regenerated. All 92 golden + error + runtime
    tests pass.
  - Dropped: new golden tests for `greet() == "hi" ? { print("ok") }, {}`, inline
    arithmetic on boc results and string interpolation of thunks. They were blocked
    on ThunkX codegen integration, and YZC-0095 removed ThunkX.

  **Out of scope for this ticket**

  - Full propagation through ALL method calls (e.g. `Thunk[String].Length`
    on user-defined types) — covered when scalar types move to Yz source
    (YZC-0031), which can generate the forwardings from the method definitions.
  - Changes to sema type inference for thunk-returning expressions.
### [x] YZC-0120 — `yzc run` never wired the compiled binary's stdin, so the new `read` builtin hit instant EOF and returned `""` instead of waiting for input ✓

  Found immediately after adding `read #(prompt String, String)` (sema symbol in
  `internal/sema/scope.go`'s `newBuiltinScope`, `builtinGoName["read"] = "std.Read"`
  in `internal/ir/lower.go`, and a `Read` runtime function in `runtime/rt/core.go`
  that prints the prompt and scans a line from `os.Stdin`) — the builtin's own
  wiring was correct, but calling it through `yzc run` printed the prompt and
  immediately returned an empty string instead of waiting for terminal input.

  **Root cause:** `cmdRun` (`cmd/yzc/build.go`) execs the compiled binary with
  `exec.Command(absPath)` and set `cmd.Stdout`/`cmd.Stderr` but never `cmd.Stdin`.
  Go's `os/exec` connects a nil `Stdin` to the null device, so `bufio.Scanner`'s
  first `Scan()` call hit EOF immediately, returning `false` with `Text() == ""` —
  a straightforward CLI plumbing gap, not a concurrency/BOC issue (`read` lowers
  to a direct forced call via `lowerBuiltinCall`, same as `print`, never wrapped
  in `std.Schedule`).

  **Fix:** added `cmd.Stdin = os.Stdin`.

  **Tests:**
  - `cmd/yzc/build_test.go` (new): `TestCmdRunConnectsStdin` calls `cmdRun`
    directly with `os.Stdin`/`os.Stdout` temporarily swapped for pipes, writes a
    scripted answer, and asserts it comes back through — confirmed to fail
    without the fix (empty `got:`) and pass with it.
  - Golden test `122_read_stdin` + new optional `.input` sidecar support in
    `test/conformance/runtime_test.go`'s `TestRuntime` (piped to the compiled
    binary's stdin when a `NNN_name.input` file exists; every other golden test
    is unaffected — stdin stays unset, same as before). `.output` captured by
    actually running the compiled binary with real piped input, not hand-written.

  `make test-full` and `make test-race` both clean.

### [x] YZC-0119 — `unquoteString` didn't resolve `\`` (or `\0`), and chained the escape passes so `\\n` could be reinterpreted as `\n` by a later pass ✓

  Found while dogfooding a real ASCII-art program: `x: "...\`888...\`888...\`888'..."`
  printed the ASCII art with the backslashes still attached (`` \`888 `` instead of
  `` `888 ``) and then cut off entirely partway through, before the source's actual
  closing quote.

  **Two separate findings, only one a bug:**

  1. **Real bug (this ticket).** `unquoteString` (`internal/ir/lower.go`) resolved
     `\n \t \r \" \' \\` via six chained `strings.ReplaceAll` calls but had no case
     for `` \` `` or `\0`. A bare backtick in a Yz string starts homoiconic
     interpolation (`` `expr` ``, spec §1.10) — there is no other way to write a
     literal backtick in a string — so `` \` `` needs to resolve to a literal
     backtick the same way `\"` resolves to a literal quote. It didn't: the
     backslash survived unresolved into the printed output. The lexer and parser
     already special-cased `` \` `` correctly (consumed as an escape pair before
     the bare-backtick-triggers-interpolation check ever saw it) — only the final
     unescaping step was missing the case.

     The chained-`ReplaceAll` approach was also independently unsound: `\\` was
     resolved *after* `\"`/`\'` but *before* `\n`/`\t`/`\r`, so an escaped
     backslash immediately followed by a plain letter (`\\n`, meaning "a literal
     backslash, then the letter n") had its `\\` resolved to `\` first, producing
     an intermediate `\n` that the next pass then wrongly turned into a real
     newline.

  2. **Not a bug — confirmed against spec, not filed.** The program's `"` string
     also contained an unescaped `""` in the middle of the ASCII art (part of the
     glyph's outline). Per the grammar in spec §1.10
     (`double_quoted = '"' { string_char | "'" | interpolation } '"'`, where
     `string_char` explicitly excludes the matching quote unless part of an
     `escape_sequence`), an unescaped `"` inside a `"`-delimited string ends the
     string — exactly what happened. The remainder of the source became a second,
     unused string-literal expression statement that silently parsed and ran with
     no error, ending exactly where it was reported. Rewriting the repro with the
     embedded quotes properly escaped (`\"`) rendered the full ASCII art
     correctly end to end, confirming the diagnosis. Verified needing no
     compiler change.

  **Fix:** rewrote `unquoteString` as a single left-to-right byte scan (matching
  the lexer's own `\` + next-char consumption model) instead of six chained
  `ReplaceAll` passes. Added `` \` `` → `` ` `` and `\0` → NUL; an unrecognized
  `\X` now passes both characters through unchanged (previous behavior,
  preserved) rather than being silently dropped.

  Golden test: `121_string_escape_backtick` — covers `` \` ``, the `\\n`
  reinterpretation-order regression, `\t`, and `\"`/`\'`/`\\`. `.output` captured
  by actually running the compiled binary, not hand-written. `make test-full` and
  `make test-race` both clean.

### [x] YZC-0117 — Array.Each / Dict.Each are Go-void but sema types `.each` as Unit-returning, so a tail-position `.each(...)` generates `return <void call>` and fails at `go build` ✓

  Found while dogfooding YZC-0116's closure-body variant: to reproduce a
  held-cown call inside a closure passed to `.each`, the closure's enclosing
  boc method needed to end with `items.each({ ... })` as its tail statement.
  That failed before the deadlock even had a chance to show up:

  ```yz
  Printer: {
      print_all #(items [Int]) {
          items.each({ v Int; print("${v}") })
      }
  }
  main: {
      p: Printer()
      p.print_all([10, 20, 30])
  }
  main()
  ```

  ```
  ./main.go:19:9: a.Each(func(v std.Int) std.Unit {…}) (no value) used as value
  ```

  **Root cause:** sema types `.each` on both `ArrayType` and `DictType` as
  returning `TypUnit` (`internal/sema/analyzer.go`'s `fieldType`), same as
  every other side-effecting builtin (`print`, etc.). But
  `runtime/rt/collections.go`'s `Array[T].Each`/`Dict[K,V].Each` were declared
  with **no Go return value at all** — unlike `std.Print` and friends, which
  really do return a `Unit` Go value so that wrapping them in `return` (the
  lowerer's standard handling for a boc method's tail expression,
  `lowerBocBody`'s `case ast.Expr:`, last-element branch) produces valid Go.
  `.each` mid-body (not the tail statement) never hit this, because a
  mid-body expression-statement doesn't get `return`-wrapped — every existing
  golden test's `.each(...)` call happened to be in that position, so this
  had zero prior coverage despite `.each` itself (YZC-0113) being tested.

  **Fix:** `Array[T].Each` and `Dict[K,V].Each` now return `Unit` (`TheUnit`)
  after their loop, matching the rest of the runtime's Unit-returning-builtin
  convention. No lowerer/codegen change needed — every existing call site
  already used `.each(...)` as a statement, so the added return value is
  silently discarded there (still valid Go) and newly enables the tail-
  position shape.

  Regression coverage: `120_each_tail_return` golden + `.output` test
  (`Array.Each` and `Dict.Each` both in tail position, in the same method and
  as the whole `main` body respectively). `make test-full` and `make
  test-race` both clean before and after.

### [x] YZC-0107 — Sibling call to a non-leaf held-cown callee deadlocks when its result is forced in the same method ✓

  ```yz
  Counter: {
      countdown #(x Int, Int) {
          (x <= 0) ? { 0 }, { countdown(x - 1) }
      }
      check #(Bool) {
          countdown(3) == 0
      }
  }
  ```

  Hung with `fatal error: all goroutines are asleep - deadlock!`. `check` runs
  inside `Schedule(&self.Cown, ...)`; `countdown` correctly stays on the async
  path (self-recursive, not sync-rewrite-eligible per YZC-0008's
  `syncEligibleMethods`), but `lowerExpr`'s `*ast.BinaryExpr` case
  unconditionally wraps a non-scalar boc-call operand in `ForceExpr` — forcing
  `countdown(3)` right there, inside `check`'s own held cown. `countdown`'s
  recursive self-call then needs that same cown to finish, and it can't be
  released until the force completes it — reentrant self-deadlock.

  **Diagnosed `==` was not the trigger** by rewriting the same call through a
  hand-written `is #(n Int, Bool) { n == 0 }` method: `is_zero(countdown(3))`
  deadlocked identically, one stack frame deeper, since the force just moved
  to `is_zero`'s own body. Also verified the *fix* shape by hand before
  automating it: `r : countdown(3); r == 0` (binding the call to a name first)
  already ran correctly with zero compiler changes — the codegen for a
  `TypedDecl` whose value is a boc call already runs it inside `Schedule`,
  spawns it on the receiver's `BocGroup`, and defers the force via a `WaitStmt`
  until *after* `Schedule(...).Force()` returns and the cown is released. The
  inline form just never reached that already-correct path.

  **Fix (`internal/ir/lower.go`):** `hoistHeldCownCalls`, run at the top of
  `lowerBocBody` before `bodyHasBocCallsInStmtPos` and the main per-element
  loop, rewrites each body element in place: any call matching the new
  `isNonLeafHeldCownCall` predicate (the identical
  `currentMethodName`/`syncEligibleMethods` check `lowerCall` already used to
  decide a sibling call must stay async) that appears *nested* inside a larger
  expression — a binary operand, a call argument, a `?`'s condition, a match
  subject, a string interpolation part, ... — is spliced out into its own
  synthetic `name : call(...)` element immediately before, and replaced in
  place with a reference to that name. The element occupying the call's own
  bare top-level slot (a decl's value, a return value, a whole statement) is
  left untouched — that shape was already handled correctly.
  `bodyHasBocCallsInStmtPos` then sees the spliced-in decl exactly as it would
  a user-written one and sets up the receiver's shared `BocGroup` accordingly,
  so no new runtime machinery was needed — reducing the inline (deadlocking)
  case to the already-correct bound case was the whole fix.

  Scope, deliberately not covered: a call nested inside a match-arm or closure
  body one level further in (those bodies' own `lowerBodyShortDecl` doesn't
  yet give a boc-call RHS the spawn/wait treatment at all — hoisting a decl
  there wouldn't help); a condition-match arm's own guard expression, which is
  evaluated lazily only when control reaches that arm in the generated
  if/else-if chain and would need the hoisted spawn nested inside that
  specific branch, not lifted above the whole match (a codegen-shape change,
  not a hoist). Left for a follow-up if either is ever hit in practice.

  **Regression coverage:** `testdata/golden/119_reentrant_expr_position_force`
  — covers both the binary-operand shape (`countdown(3) == 0`) and the
  call-argument shape (`is_zero(countdown(3))`); verified deterministic across
  5 repeated `TestRuntime` runs. Also hand-verified against the ticket's
  original two repros (the `Counter`/`countdown` shape above, and a `Waitlist`
  struct boc with `has`/self-recursive `find_index`) and against combining two
  independently-hoisted calls in one expression (`countdown(3) == countdown(5)`).

---

### [x] YZC-0115 — Zero-argument generic variant constructor called from another generic context fails to compile with "cannot infer T" ✓

  Found while dogfooding a generic `find_first` helper returning a
  user-declared `Option(T)`:

  ```yz
  Option: { T; Some(value T); None() }
  find_first #(xs [T], Option(T)) {
      (xs.length() == 0) ? { Option.None() }, { Option.Some(xs.at(0)) }
  }
  ```
  failed only at `go build`:
  `in call to NewOptionNone, cannot infer T (declared at ./main.go:24:20)`.

  **Root cause:** `variantTypeArgs` (`internal/ir/lower.go`) computes explicit
  Go type arguments for a qualified variant constructor call
  (`Shape.Circle(5)` → `NewShapeCircle[...](...)`, YZC-0065) from
  `l.analyzer.ExprType(c)` — the call's own sema type. It only handled that
  type being a `*sema.GenericInstType` with concrete `TypeArgs` already
  filled in (e.g. `Option(Int)`); for `Option.None()` returned directly from
  a boc that is *itself* generic over the same type param (nothing at the
  call site ever pins T down to a concrete type), sema instead hands back the
  bare, uninstantiated `*sema.StructType` (`TypeParams: ["T"]`, no
  `GenericInstType` wrapper at all) — a shape the function didn't recognize,
  so it fell through to "no explicit args needed" and left Go's own
  inference to fend for itself. For a zero-argument generic function call
  (`None()` takes no value args), Go has no argument to infer T from, and it
  does not infer a generic function's type params purely from the enclosing
  `return` statement's declared type — hence "cannot infer T".

  Separately, even the already-handled `GenericInstType` path had the same
  gap one level down: if a *concrete* instantiation's `TypeArgs` slice
  contained an unresolved `*sema.GenericType` element (same shape, nested one
  level deeper), the existing code treated "still generic" as "give up" and
  returned `nil` instead of emitting that type param's name directly.

  **Fix (`internal/ir/lower.go`):** `variantTypeArgs` now accepts either
  shape — a `*sema.GenericInstType` (using its `TypeArgs`) or a bare
  `*sema.StructType` with `TypeParams` (falling back to the type param names
  themselves, since they're the enclosing generic function's own Go type
  parameters and valid to reference directly in its body) — and, in both
  cases, emits an unresolved `*sema.GenericType` argument by name rather than
  bailing out.

  **Regression coverage:** `testdata/golden/118_generic_variant_zero_arg_ctor`.

  **Verified against a more realistic repro** — a generic `Stack` struct with
  a `pop #(Option(T))` method — which surfaced what looked like a second bug
  (`r.value.ToStr undefined (type any has no field or method ToStr)`) but
  turned out to be a pre-existing, unrelated limitation triggered by an empty
  array literal (`Stack(items: [])`) leaving `T` unresolved to `any` for the
  whole instance; with a non-empty initial array the same code compiles and
  runs correctly. Not a new finding — no ticket filed for it.

### [x] YZC-0114 — Generic struct's homoiconic repr leaks the full Go import path for a nested generic type argument ✓

  Found while dogfooding the backtick (homoiconic) print form on a generic
  struct instantiated with a std collection type:

  ```yz
  Box: { T; value T }
  main: { b : Box(value: [1, 2, 3]); print("`b`") }
  ```
  printed `Box(Array[yz/runtime/rt.Int], value: [1, 2, 3])` instead of
  `Box(Array[Int], value: [1, 2, 3])`.

  **Root cause:** the generated `String()` method for a generic struct calls
  `std.YzTypeName(self.<firstTypeParamField>)` (`internal/codegen/codegen.go`)
  to render its type argument. `YzTypeName` (`runtime/rt/types.go`) falls back
  to `reflect.TypeOf(v).Name()` for any non-scalar type. For an ordinary
  user-defined struct, `Name()` correctly omits the package qualifier. But for
  a *generic instantiation* (e.g. `rt.Array[rt.Int]`), Go's reflect package
  synthesizes `Name()` from the type arguments' fully package-qualified
  `String()` form, so a std collection type argument still leaks its full
  import path even though the outer type's own name is unqualified — a known
  quirk of Go's generics reflection support, not something under this
  package's control.

  **Fix (`runtime/rt/types.go`):** `YzTypeName` now strips any
  `path/to/pkg.`-shaped prefix from `t.Name()`'s result via a regex
  (`importPathPrefix`), covering nested type arguments that `Name()` can't
  otherwise be told to qualify differently.

  **Regression coverage:** `testdata/golden/117_generic_homoiconic_type_arg`.

### [x] YZC-0113 — `Dict.each` documented in spec but never implemented (no sema case, no runtime method) ✓

  Found while dogfooding dict iteration:

  ```yz
  d : ["a": 1, "b": 2, "c": 3]
  d.each({ k String, v Int; print("${k} = ${v}") })
  ```
  failed only at `go build`: `d.Each undefined (type rt.Dict[rt.String, rt.Int]
  has no field or method Each)`.

  spec/10-standard-library.md §10.8 documents `each` as a required Dict method
  (`#(f #(key K, val V))`, "Iterate over entries") alongside `at`/`set`/`has`/
  `length` (all fixed for YZC-0104) and `remove`/`keys`/`values` (still
  missing — not part of this fix, see below).

  **Root cause:** `DictType`'s `fieldType` case in `internal/sema/analyzer.go`
  (added for YZC-0104) covers `at`/`at_opt`/`has`/`length`/`set` but has no
  `each` case, so it fell through to the same "extensible — no error for
  unknown dict methods" `Unknown` default YZC-0104 fixed for the other
  methods. Unlike YZC-0104 though, `runtime/rt/collections.go`'s `Dict[K, V]`
  also had no `Each` method at all — closure argument type-checking still
  worked (the closure's own explicit param types, `k String, v Int`, are what
  lowering actually uses, matching how `Array.each` already works), so this
  compiled clean through sema and only broke at the Go compile step.

  **Fix:**
  - `internal/sema/analyzer.go`: added an `each` case to `DictType`'s
    `fieldType` switch (`Returns: []Type{TypUnit}`, matching `ArrayType`'s
    own parameterless-`BocType` pattern for `each`).
  - `runtime/rt/collections.go`: added `Dict[K, V].Each(fn func(K, V) Unit)`.
    Iterates in ascending key order (sorted by `StringifyRepr`, reusing the
    same comparison `Dict.String()` already sorts by) rather than Go's
    randomized map iteration order — otherwise the same Yz program would
    print entries in a different order on every run.

  **Regression coverage:** `testdata/golden/116_dict_each` — verified
  deterministic across 5 repeated `TestRuntime` runs.

  **Deliberately out of scope:** `remove`, `keys`, `values` (spec §10.8's
  other missing Dict methods) are not implemented here. `keys`/`values` are
  likely equally straightforward, but `remove`'s semantics need a decision
  this fix didn't make: `Dict.set` is copy-on-write (returns a new `Dict`;
  only `d[k] = v` index-assignment sugar auto-reassigns the caller's
  variable — a direct `d.set(k, v)` dot-call silently discards the update),
  and it's unclear whether `remove` should follow that same copy-on-write
  convention or actually mutate in place. Left as a follow-up rather than
  guessed at.

### [x] YZC-0111 — Cond-match arm with a multi-statement body block emits an uncalled closure literal ✓

  Found while dogfooding the `continue` fallthrough example straight from
  spec/07-control-flow.md's "Match with `continue`" section — it didn't
  compile:

  ```
  ./main.go:16:3: func() std.Unit {…} (value of type func() rt.Unit) is not used
  ```

  Minimized further to prove `continue` wasn't the cause: *any* cond-match arm
  whose body needs its own `{ }` block (because it has more than one
  statement) triggers it, e.g.:

  ```yz
  match {
      x > 0 => {
          print("positive")
          print("multi-statement arm")
      }
  }, {
      x > 10 => print("and greater than 10")
  }, {
      print("done")
  }
  ```

  A single-expression arm (`x > 10 => print(...)`, no extra braces) was fine —
  only a braced multi-statement arm broke.

  **Root cause:** `parseConditionalBoc` (`internal/parser/parser.go`) parses an
  arm's body with a generic per-element loop (`parseBocElement` in a loop until
  the arm's own closing brace). When the body after `=>` is itself written as
  `{ stmt1; stmt2 }`, that loop runs exactly once and the single "element" it
  parses is the *entire nested block* as one opaque `*ast.BocLiteral` node —
  `ConditionalBoc.Body` ends up as a one-element slice wrapping it, instead of
  the flattened `[stmt1, stmt2]` its own doc comment promises
  ("Body []Node // Stmt | Expr"). Every downstream arm-body lowering function
  (`lowerElementStmts`, `lowerMatchArmBody` in `internal/ir/lower.go`) assumes
  `Body` is already flat, so the wrapping `*ast.BocLiteral` got lowered as an
  ordinary expression instead — `lowerBocLitExpr` turns a plain (no method
  fields) boc literal into an `ir.ClosureExpr` (a Go func literal *value*,
  meant to be passed around, e.g. to `.each(...)`) — and that closure value
  then got emitted as a bare statement, never invoked. `?`'s branches
  (`ConditionalExpr.TrueCase`/`FalseCase`) don't have this bug because they're
  typed as `*ast.BocLiteral` fields directly and lowering always unwraps
  `.Elements` explicitly — `ConditionalBoc.Body`'s `[]Node` shape was the only
  place a nested block could silently masquerade as a flat statement list.

  **Fix (`internal/parser/parser.go`):** `parseConditionalBoc` now checks,
  right after the optional `cond =>`, whether the next token is `{`. If so, it
  parses that nested block as its own boc literal (`parseBocLiteral`) and sets
  `arm.Body` to its `.Elements` directly (flattened), then expects the arm's
  own closing brace immediately after. The old per-element loop is unchanged
  and still handles the no-extra-braces (single-expression, or bare
  comma/semicolon-separated) case exactly as before.

  **Regression coverage:** `testdata/golden/115_match_arm_body_block` — a
  multi-statement cond-match arm now compiles and runs correctly.

  **Follow-on finding:** fixing this exposed a second, separate bug — filed as
  [YZC-0112](tickets/YZC-0112.md): `continue` inside a match arm (spec §7.3's
  fallthrough-to-next-branch keyword) is completely unimplemented and silently
  a no-op, rather than actually falling through.

### [x] YZC-0110 — Bare identifier inside any closure/anonymous-boc body silently skips undefined-symbol checking ✓

  Found while dogfooding HOF closures: `xs.each({ n Int -> print(n) })` (using
  `->` by mistake — Yz's actual HOF closure syntax has no arrow, it's
  `{ n Int; print(n) }`) did not error at the Yz level at all. Instead it
  produced broken generated Go:

  ```
  ./main.go:16:4: syntax error: unexpected >, expected expression
  ```

  Minimized further to prove it wasn't about `->` specifically — any genuinely
  undefined identifier used as a bare statement inside a closure/anonymous boc
  body has the same problem:

  ```yz
  main: {
      xs : [1, 2, 3]
      xs.each({ n Int; totallyUndefinedName; print(n) })
  }
  ```
  compiled clean through sema and only failed at `go build`:
  `./main.go:16:3: undefined: totallyUndefinedName`.

  **Root cause:** `analyzeStructBoc` (`internal/sema/analyzer.go`) is the
  uniform path for analyzing *any* anonymous boc literal body — struct/singleton
  bocs, but also every closure passed to a HOF (`.each`/`.filter`/`.map`) and
  every match-arm body (`analyzeExpr`'s `case *ast.BocLiteral`, doc comment:
  "every anonymous boc literal gets BocLiteralType"). Its per-element switch
  had a `case *ast.Ident:` meant to register single-letter generic type params
  (`T`, `V`, `K` declared bare on their own line, lexed as `GENERIC_IDENT`) —
  but the branch matched on the Go AST type alone, not on `TokType`, so it fired
  for *any* bare-Ident statement, including ordinary lowercase identifiers and
  even invalid stray tokens like `->` (which the lexer emits as a `NON_WORD`
  identifier per existing "`->`/`<=>`" symbol-token conventions). Every such
  element was unconditionally registered as a new `GenericType` symbol in
  scope — silently succeeding — instead of being resolved as a real reference
  and validated by `analyzeIdent` (which is what correctly produces
  `undefined: X` for the exact same identifier used at true top level, e.g.
  inside `main: { ... }`'s own body, since that path goes through
  `analyzeBocBody`, not `analyzeStructBoc`).

  **Fix (`internal/sema/analyzer.go`):** gated the generic-type-param
  registration on `e.TokType == token.GENERIC_IDENT`; every other bare Ident
  element now falls through to ordinary expression analysis (`a.analyzeNode`),
  the same as the `default:` case, so an undefined or malformed identifier is
  flagged with a proper `undefined: %s` source-level error instead of being
  silently absorbed as a fabricated generic type.

  **Regression coverage:** `test/conformance/testdata/errors/29_undefined_ident_in_closure.yz`
  (+ `.error`) — a genuinely undefined identifier inside a HOF closure body now
  produces `undefined: totallyUndefinedName` instead of compiling to broken Go.
  This case doesn't need the `examples/`-level treatment other recent tickets
  did: it reproduces identically through the golden-test driver's unwrapped
  `compile()` path (no file-wrap involved — the bug lives in anonymous boc
  literal analysis, which runs the same regardless of file-wrap), so a plain
  error-conformance fixture is sufficient.

### [x] YZC-0109 — Recursive/mutually-recursive type declarations only resolve in golden tests, not through the real CLI ✓

  Found while trying to write a linked-list-shaped example for further dogfooding.
  Minimal repro — the *exact same source* as golden test `83_recursive_struct_type`
  (`Node: { value Int; next Node }` + a function taking `n Node`) — fails when run
  through the actual compiler:

  ```
  $ yzc run <dir with that exact source>
  error: undefined type: Node
  ```

  Also reproduced with golden `66_forward_type_ref`'s exact mutually-recursive
  `Wrapper`/`Inner` source, and with a new shape (a variant constructor's own
  field self-referencing its enclosing type: `List: { Cons(head Int, tail List),
  Nil() }`) — all three fail identically via `yzc run`/`yzc build`, despite their
  golden-test counterparts (YZC-0057, YZC-0077) being marked closed and green.

  **Root cause:** `sema.AnalyzeFile`'s first pass (`internal/sema/analyzer.go`)
  pre-registers a stub `*StructType` for every uppercase type name at the true
  top level of `sf.Stmts`, so a field type that forward- or self-references
  another type resolves against a stable pointer instead of erroring "undefined
  type." The conformance-test driver (`test/conformance/conformance_test.go`'s
  `compile`) calls `AnalyzeFile` directly on the parsed source, so `Node`/
  `Wrapper`/`Inner` sit at true top level and the golden tests pass. But the
  real CLI (`cmd/yzc/build.go`'s `compilePackageDir`) unconditionally wraps
  *every* file's `sf.Stmts` in a synthetic boc literal named after the file
  first (spec §9 invariant 1+2, needed so every file is "the body of a boc
  named after the file") — before `AnalyzeFile` ever sees it. That buries
  every top-level type declaration one level inside the wrapper's
  `BocLiteral.Elements`, where `AnalyzeFile`'s first pass never looks (it only
  scans `sf.Stmts` itself), so no stub ever gets pre-registered and any
  forward/self-reference in a nested type's own field resolution hits
  `resolveTypeExpr`'s `undefined type: %s` error. This is the same blind spot
  documented for YZC-0102/0103 (golden fixtures bypass the root-file auto-wrap
  path entirely) but far more consequential: it doesn't just miss uppercase
  root files, it silently breaks every self-referential or mutually-recursive
  type in every real `.yz` file, while the two tickets that specifically claim
  to guarantee this feature (YZC-0057, YZC-0077) both stayed green throughout.

  **Fix (`internal/sema/analyzer.go`):**
  - Added `preRegisterNestedTypes`, mirroring `AnalyzeFile`'s first pass
    (reusing its `topLevelTypeName` classifier) but over a boc literal's own
    `Elements` — called at the top of `analyzeStructBoc`, alongside the
    existing `preRegisterSiblingMethods` call, so every level of nesting gets
    the same forward-reference stub treatment the true top level already had.
  - `analyzeStructBoc`'s stub-reuse check changed from `a.fileScope.LookupLocal(name)`
    to `a.currentScope.Lookup(name)` (a scope-chain walk): at true top level
    `currentScope`'s parent chain still reaches `fileScope` (same result as
    before), but when nested, the chain now also reaches the enclosing body
    scope where `preRegisterNestedTypes` planted the stub.

  Regression coverage: `examples/recursive_type_forward_ref` (all three
  shapes — plain self-reference, mutual recursion, variant-constructor
  self-reference — through actual `yzc build`/`run`), since, like
  `examples/sibling_calls` and `examples/bare_variant_root`, golden fixtures
  structurally cannot exercise the file-wrap path. Verified the example fails
  with the pre-fix code (`undefined type: Node`/`Inner`/`List`) and passes
  post-fix. `go build ./...`, `make test-full`, and `make test-race` all
  green: 108 golden + 25 error conformance tests passing, unchanged (this bug
  had zero golden coverage by construction).

### [x] YZC-0108 — Variant match with a trailing default arm misdetected as a boolean-condition match ✓

  Found while continuing to dogfood past `examples/_wip/library` (a `Shape` variant
  with `Circle`/`Square`/`Triangle` and a default `{ 0.0 }` arm). Minimal repro:

  ```yz
  Pet: {
      Cat(name String),
      Dog(name String),
  }
  describe #(pet Pet, String) {
      match pet
          { Cat => "cat ${pet.name}" },
          { "unknown" }
  }
  main: {
      print(describe(Cat("Whiskers")))
      print(describe(Dog("Rex")))
  }
  main()
  ```

  Failed with `undefined: Cat` at `go build`. The two-variant, no-default form
  (`match pet { Cat => .. }, { Dog => .. }`) already worked correctly (see
  `examples/variant`, golden `25_generic_variant`) — this only broke once a
  default arm (a bare boc with no `=>`) was added.

  **Root cause:** `tryLowerDiscriminantMatch`/`tryLowerDiscriminantMatchExpr`
  (`internal/ir/lower.go`) build a Go `switch` on the subject's `_variant` tag by
  calling `armVariantName` on every arm to get its constructor name.
  `armVariantName` correctly returns `false` for a default arm (`arm.Condition
  == nil` — there's no constructor name to extract), but both callers treated
  *any* `false` from `armVariantName` as "this isn't a discriminant match at
  all" and aborted the whole switch-lowering attempt for every arm, not just the
  default one. Lowering then fell through to the generic boolean-condition match
  path (`lowerMatchExpr`'s fallback / `tryLowerMatch`'s if-chain), which treated
  `Cat`/`Dog` as bare boolean identifiers to call `.GoBool()` on — undefined
  globals, hence the Go build error.

  **Fix (`internal/ir/lower.go`, `internal/ir/ir.go`, `internal/codegen/codegen.go`):**
  - Added `SwitchCase.IsDefault bool` — a case with no `ConstName` to match on.
  - Both `tryLowerDiscriminantMatch` and `tryLowerDiscriminantMatchExpr` now
    special-case `arm.Condition == nil` *before* calling `armVariantName`,
    appending an `IsDefault` case instead of aborting.
  - `emitSwitchStmt`/`emitSwitchIIFE` (`internal/codegen/codegen.go`) emit Go's
    `default:` instead of `case ConstName:` when `IsDefault` is set.

  Regression coverage: golden test `114_variant_match_default` (both
  expression-position `describe` and statement-position `announce` forms, since
  the two lowering paths had independent copies of the same bug). `go build
  ./...`, `make test-full`, and `make test-race` all green: 108 golden + 25
  error conformance tests passing (was 107).

### [x] YZC-0106 — Self-recursive `#(...)` boc with non-Unit return produced a Schedule closure hardcoded to `func() std.Unit` ✓

  Surfaced while fixing YZC-0105 — this is what remained once a value-returning
  `?:` as a boc's last statement was fixed for the ordinary (non-recursive)
  case. Minimal repro:

  ```yz
  count_down #(n Int, String) {
      n <= 0 ? {
          "done"
      }, {
          count_down(n - 1)
      }
  }
  main: {
      print(count_down(3))
  }
  main()
  ```

  Failed with `cannot use func() std.String {...}() (value of struct type
  rt.String) as rt.Unit value in return statement`, immediately followed by a
  second error on the fallback path (`cannot use std.TheUnit ... as rt.String
  value in return statement`).

  **Root cause:** not what the ticket originally guessed. `lowerBocBody`
  (`internal/ir/lower.go`) always returns its result as a single
  `[]Stmt{ExprStmt{ThunkExpr}}` regardless of what's inside — the
  `len(bocBodyStmts)==1` special case in `lowerBocDeclAsSingleton` (~line 2582)
  was never actually bypassed. The real bug was in `bodyHasBocCallsInStmtPos`
  (~line 4059), which decides whether the body needs a `BocGroup` for spawned
  child-boc calls. It recursed into a `ConditionalExpr`'s branches looking for
  boc calls unconditionally — including when the conditional is the body's
  *last* element with a non-`Unit` result type, a shape that `lowerBocBody`
  lowers as a value-returning IIFE (`return func() T { if ... }()`), not as a
  statement-position `IfStmt` with spawned branches. `count_down`'s recursive
  self-call inside the `?:`'s false branch tripped this false positive.

  That false positive created an unused `_bg0 := &std.BocGroup{}` and, because
  `bgVar != "" && !didEmitWait` was checked without also checking whether the
  loop had already emitted a terminal `ReturnStmt` for the IIFE, appended a
  dangling `WaitStmt{_bg0}` *after* that return — dead code, but its presence
  made codegen's `thunkFindWaitIdx` detect a wait and switch to the
  split-BocGroup `Schedule` pattern (`internal/codegen/codegen.go`,
  `emitThunk`), whose inner closure signature is hardcoded to `func() std.Unit`
  since that pattern normally wraps spawn-registration code, not a value
  return. Hence the type mismatch.

  **Fix (`internal/ir/lower.go`):**
  - `bodyHasBocCallsInStmtPos` now takes `resultType` and skips scanning a
    last-element `ConditionalExpr`'s branches when `resultType != "std.Unit"`
    — mirroring the exact gating condition (`isConditional && (!isLast ||
    resultType == "std.Unit")`) that `lowerBocBody`'s main loop already uses
    to decide IfStmt-with-spawns vs. value-returning IIFE.
  - The trailing `bgVar` `WaitStmt` append in `lowerBocBody` now also checks
    that the body doesn't already end in a `ReturnStmt`, as a defensive guard
    against the same dead-code-after-return shape recurring through some other
    path.

  Regression coverage: golden test `113_self_recursive_return` (the
  `count_down` repro above), reachable through the ordinary golden-test
  compilation path since this is a pure lowering/codegen bug, not a root-file
  auto-wrap issue like YZC-0102/0103. `examples/_wip/library`'s
  `members.yz` self-recursive `top_borrower`/`max_from` method now builds and
  runs correctly end-to-end — the library dogfood example is fully unblocked.

  `go build ./...`, `go test ./...`, and `go test -race -count=1 ./...` all
  green: 107 golden + 25 error conformance tests passing (was 106).

### [x] YZC-0103 — Uppercase root file with only bare variant constructors was not recognized as a type decl ✓

  Found via the same dogfooding pass as YZC-0102/0104/0105/0106
  (`examples/_wip/library/`). Minimal repro:

  ```yz
  // BorrowResult.yz
  Approved(book Book)
  Denied(reason String)
  ```

  Produced `error: undefined: Approved` / `undefined: book` — `Approved(book Book)`
  parsed as a call-expression statement, not a variant-constructor declaration.

  Before fixing, checked whether a trailing comma after `Approved(book Book)`
  was the actual missing ingredient (raised as a possibility — commas
  separate elements inside an explicit boc literal, so maybe the parser needed
  one to disambiguate a constructor list from a statement sequence). Tested
  directly: with and without a trailing comma, the bare-root-file repro fails
  identically. Cross-checked against existing passing fixtures using an
  **explicit** `Name: { ... }` boc literal — golden `64_infix_match` and
  `86_result_type` use no commas between constructors, `examples/variant`
  uses commas — both forms already pass today, proving the separator
  (comma/semicolon/newline) is just the generic boc-body statement separator,
  irrelevant to constructor-vs-call recognition.

  **Root cause:** `inTypeBoc` (`internal/parser/parser.go`) is the flag that
  makes `parseBocElement` route a bare `TYPE_IDENT '(' ... ')'` element to
  `parseVariantDef` instead of `parseStatement`. It is set only inside
  `finishShortDecl`, when the parser sees the literal text
  `TYPE_IDENT ':' '{'` (e.g. `Pet: { Cat(...), Dog(...) }`). A bare root file
  like `BorrowResult.yz` never contains that text — the wrapping
  `BorrowResult: { ... }` `ShortDecl`/`BocLiteral` is synthesized by
  `cmd/yzc/build.go` *after* parsing (YZC-0092/93's always-wrap), so
  `inTypeBoc` was never true while `Approved(book Book)` was being parsed,
  regardless of comma placement.

  **Fix:**
  - `internal/parser/parser.go`: added `Parser.EnableTypeBoc()`, an exported
    setter for `inTypeBoc`. Changed `ParseFile`'s top-level loop to call
    `parseBocElement` instead of `parseStatement` directly (a no-op for
    ordinary files, since `parseBocElement` falls through to `parseStatement`
    whenever `inTypeBoc` is false).
  - `cmd/yzc/build.go`: at both file-wrapping call sites (`compilePackageDir`
    and the Invariant-5 `foo.yz`+`foo/` merge loop), call `p.EnableTypeBoc()`
    before `p.ParseFile()` whenever the file's stem is uppercase
    (`token.LookupIdent(name) == token.TYPE_IDENT`), matching the same
    filename-capitalization convention already used to decide file-wrapper
    naming.

  Regression coverage: `examples/bare_variant_root` (a two-file example —
  uppercase `Shape.yz` with bare `Circle(...)`/`Rectangle(...)` constructors,
  no wrapping braces, plus a `main.yz` matching on both) with a `main.output`
  sidecar. Golden-test coverage isn't possible here since golden fixtures
  bypass the root-file auto-wrap path entirely (same reasoning as
  YZC-0102/`examples/sibling_calls`). `examples/_wip/library/BorrowResult.yz`
  reverted to its natural bare form (the YZC-0093 workaround comment removed).

  `go test ./...` and `go test -race -count=1 ./...` green, 106 golden + 25
  error conformance tests passing (unchanged — this fix has no golden-test
  surface).

---

### [x] YZC-0105 — `?:` conditional as a boc's final return value was discarded ✓

  Found via the same dogfooding pass as YZC-0102/0103/0104/0106
  (`examples/_wip/library/`). Minimal repro (nesting turned out not to be
  required — a single-level `?:` failed identically):

  ```yz
  pick #(x Int, String) {
      x > 0 ? {
          "positive"
      }, {
          "non-positive"
      }
  }
  ```

  Generated Go always fell through to an unconditional `return std.TheUnit`,
  discarding whatever the conditional computed, even though `pick`'s declared
  return type is `String`.

  **Root cause, two separate bugs in the same feature:**

  1. `lowerBocBody` (`internal/ir/lower.go`) tried `tryLowerConditional` (which
     lowers a `?:` to a statement-position `IfStmt`) unconditionally on every
     element, before ever checking `isLast`. `match` already had its
     statement-form check correctly scoped to `!isLast`, but the `?:` check ran
     first and intercepted unconditionally, so a `?:` in final/return position
     never reached the branch further down that returns a value.
  2. Once (1) was fixed to let a last-position `?:` fall through to
     `lowerConditionalExpr` (the existing expression-position IIFE lowerer),
     that function's own result-type inference was separately broken: it read
     `l.analyzer.ExprType(cond.TrueCase)` and checked for `*sema.BocType`, but
     a conditional branch's boc literal is typed by sema as `*sema.BocLiteralType`
     (see `Analyzer.analyzeBranchBody`) — never `*sema.BocType` — so the check
     always missed and silently defaulted to `std.Unit`. Fixed to use
     `l.analyzer.ExprType(cond)` (the whole `ConditionalExpr`, which sema's own
     `analyzeExpr` case already unwraps to the branch's actual return value),
     mirroring how `lowerMatchExpr` computes its own result type.

  **A regression caught before landing:** the first attempt at (1) gated
  `tryLowerConditional` on `!isLast` unconditionally, which broke every
  `while`-shaped Unit-returning recursive boc (`05_while`, `38_recursive_boc`,
  `39_local_boc_recursive` all deadlocked) — routing a Unit-returning tail
  conditional through the value-returning IIFE path breaks the BocGroup/spawn
  scheduling a recursive self-call inside it needs. Fixed by keeping the plain
  `IfStmt` path whenever `resultType == "std.Unit"`, regardless of `isLast` —
  gated on a side-effect-free syntactic check (not calling `tryLowerConditional`
  itself, which lowers sub-expressions) so it's invoked at most once.

  Golden test: `112_conditional_return_value` (nested `?:`, both single- and
  two-level, as a function's final statement) plus `.output` sidecar.
  `go test ./...` and `go test -race -count=1 ./...` green, 106 golden + 25
  error conformance tests passing.

  **Follow-up filed as YZC-0106**: fixing this surfaced a separate, narrower bug
  in self-recursive `#(...)`-declared bocs with a non-Unit return type — see its
  own tasks-detail entry.

---

### [x] YZC-0104 — Dict dot-call methods had no sema type-inference case and widened to `any` ✓

  Found via the same dogfooding pass as YZC-0102/0103/0105 (`examples/_wip/library/`).
  Minimal repro:

  ```yz
  Book: { title String }
  books : ["Dune": Book("Dune")]
  show #(title String) {
      b : books.at(title)   // b gets Go type `any`, not `*Book`
      print(b.title)        // compile error: any has no field title
  }
  ```

  **Root cause:** `Analyzer.fieldType` (`internal/sema/analyzer.go`) is the function
  that types a `object.member` expression, including dot-called builtin-collection
  methods. It has a full `case *ArrayType:` switch covering `filter`/`each`/`map`/
  `any`/`all`/`length`/`is_empty`/`at`/`append` (proven by golden
  `103_array_typed_field`'s `b.names.at(1)`) — but had **no `case *DictType:` at
  all**. Any dot-called Dict method (`.at`, `.has`, `.at_opt`, `.length`, `.set`)
  fell straight through to the `default: return Unknown` case, which lowers to
  Go's `any`. Every existing golden/example use of dicts went through the index
  operator (`d[k]`, `d[k] = v`) or plain field access, never a dot-called method,
  so this had zero prior coverage — it wasn't a regression, just never
  implemented.

  This explains the cascading errors seen downstream in the library example: a
  `.filter({ t String; books.at(t).copies > 0 })` closure body built on an
  `any`-typed `books.at(t)` inferred `any` as its own return type instead of
  `Bool`, failing to satisfy `Array.Filter(fn func(T) Bool)`.

  **Fix:** added `case *DictType:` to `fieldType`, mirroring the `ArrayType` case
  exactly — `at` → `Val`, `at_opt` → `Option(Val)`, `has` → `Bool`, `length` →
  `Int`, `set` → the dict type itself, each wrapped in `&BocType{Returns: [...]}`
  to match how the array methods signal "this is a call, not a plain field."

  Golden test: `111_dict_methods` (`.has`, `.at`, `.length` on a `Dict[String,
  Book]`) plus `.output` sidecar — unlike YZC-0102, this one doesn't need the
  root-file auto-wrap path, so a normal golden fixture gives real regression
  coverage. Also validated by the (still in-progress) `examples/_wip/library`
  dogfood program advancing past this class of error entirely. `go test ./...`
  and `go test -race -count=1 ./...` green, 105 golden + 25 error conformance
  tests passing.

---

### [x] YZC-0102 — Sibling calls inside an auto-wrapped root file lower to a nonexistent global instead of `self.method()` ✓

  Found while dogfooding a larger example (`examples/_wip/library/`). Minimal repro:

  ```yz
  first #() {
      second()
  }
  second #() {
      print("hi")
  }
  ```

  `yzc build` compiled this to invalid Go — `first()`'s body called `Second.Call()`,
  a reference to a top-level package var that was never generated, instead of
  `self.second()`. Confirmed independent of declaration order (both callee-before-
  caller and callee-after-caller failed the same way).

  **Root cause:** `lowerer.lowerCall` (`internal/ir/lower.go`) had two separate
  mechanisms for resolving a bare-identifier call: a generic "is this name a known
  top-level symbol" block that does `sym := l.analyzer.LookupInFile(id.Name)` and,
  among other cases, treats any `*sema.BocType` symbol with a non-nil node and no
  parent type as a "plain body singleton" (emitting `Capitalize(name).Call(args)`);
  and the correct sibling-method check further down, `if l.recvMethods[id.Name] &&
  l.recvName != "" { ... self.method(...) ... }`. The first block ran unconditionally
  before the second and won whenever both matched. It never fired for a method
  nested inside an explicitly-written singleton (e.g. `counter: { value: {...} }`)
  because that method's symbol lives in `counter`'s own child scope, invisible to
  `LookupInFile` (file-scope only). But a root `.yz` file is auto-wrapped into a
  synthetic top-level boc (YZC-0092 "always-wrap"), so a sibling declared directly
  in that file has its symbol registered at file scope, where `LookupInFile` *does*
  find it — so the generic block incorrectly won.

  This is a lowering-stage bug, distinct from YZC-0101 (a sema resolution bug,
  fixed in `analyzeStructBoc`). It had zero conformance-suite coverage because
  golden `.yz` fixtures are compiled directly, bypassing the root-file auto-wrap
  path in `cmd/yzc/build.go` entirely — so it affected nearly any real multi-function
  `yzc build` project without ever tripping a golden test.

  **Fix:** guard the generic top-level-lookup block in `lowerCall` so it never
  fires when the name already resolves as a sibling of the current receiver —
  added `!isSiblingSelfCall` (computed from `l.recvMethods[id.Name] && l.recvName
  != ""`) to its entry condition, letting execution fall through to the existing,
  correct `self.method()` handling.

  New test: `examples/sibling_calls` (two top-level functions each calling the
  other, one backward reference and one forward reference, plus a `.output`
  sidecar) — a golden test cannot exercise this bug since golden fixtures bypass
  the root-file auto-wrap path; this is deliberately an `examples/`-level
  regression test instead. `go test ./...` and `go test -race -count=1 ./...`
  green, 104 golden (unchanged — no new golden test) + 25 error conformance tests
  passing, plus the new `examples/sibling_calls` example.

---

### [x] YZC-0101 — Sibling method call fails sema resolution when callee is declared after caller ✓

  `Analyzer.analyzeStructBoc` (`internal/sema/analyzer.go`) analyzed `b.Elements` in a single
  forward pass, fully resolving each method body (via `analyzeShortDecl`) before looking at the
  next element, so a call to a sibling method declared *later* in the same singleton/struct body
  had nothing in scope to resolve against and failed with `undefined: <name>`. The lowerer's own
  `collectMethodNames` (`internal/ir/lower.go`) already made this order-independent one phase
  too late to help sema.

  **Fix:** new `Analyzer.preRegisterSiblingMethods` runs at the top of `analyzeStructBoc`, before
  the main loop, and registers an approximate stub symbol (`BocType` or `StructType`, mirroring
  the existing self-recursion pre-registration in `analyzeBocDecl`/`analyzeBocDeclNode`) for every
  method-shaped `ShortDecl`/`BocDecl` sibling, using the same selection criteria as
  `collectMethodNames`. Each stub is overwritten with its real, fully-analyzed symbol when the
  main loop reaches that element. For the `BocDecl` (explicit-signature) case, the stub's params
  come from a real `resolveBocSigParams` call whose diagnostics are discarded (`a.errors`
  snapshot/restore) since the main loop re-resolves the signature for real and would otherwise
  report the same problem twice.

  Golden test: `110_sibling_forward_ref` (`counter` with `increment`/`value` in that declaration
  order, `increment` calling `value()` forward) plus `.output` sidecar. `go test ./...` and
  `go test -race -count=1 ./...` green, 104 golden + 25 error conformance tests passing.

---

### [x] YZC-0008 — Same-cown reentrant scheduling deadlock ✓

  Fixed manifestations 1 (local boc vars / sibling methods sharing genuine state) and 4 (method
  call on a cown held via an enclosing `ScheduleMulti`). Both were the same root cause: a
  held-cown call reached through a *nested* expression position (a call argument or a
  string-interpolation part) bypassed every existing held-cown-to-sync mechanism, which only
  checked top-level statement expressions.

  **Part A** (`internal/ir/lower.go`): `isBocMethodCall`'s struct-instance branch and `lowerCall`'s
  matching dispatch now check `closureHeldCowns` before treating a call as async, mirroring
  `trySyncExpr`'s existing narrow check — reused directly rather than duplicated.
  `lowerInterpString` needed the same check added by hand, since it builds its `ToStr()`
  `MethodCall` without going through `lowerCall` at all.

  **Part B** (`internal/ir/lower.go`): `isBocMethodCall`'s bare-`Ident` branch and `lowerCall`'s
  `recvMethods` dispatch now rewrite a sibling-method call to the sync body (`self.foo()` instead
  of `self.Foo()`) when the callee is a "leaf" method — its own body makes no boc calls of its
  own (`syncEligibleMethods`, computed via a new `nodeHasBocCall` AST walker). This restriction was
  required, not just conservative: a *non-leaf* sibling (e.g. a self-recursive method like
  `39_local_boc_recursive`'s `f`) may itself have pending sub-work that needs `self`'s cown
  released before it can complete, so sync-rewriting a call to it can deadlock even though the
  call target is a plain sibling method. Genuine self-recursion is excluded the same way (new
  `currentMethodName` field), independently of `IsRecursive`/`selfBocDeclName`, which turned out
  not to cover this code path.

  Golden tests: `.output` sidecar added to `37_local_boc_var` (previously untested by
  `TestRuntime`, which is why this deadlock went undetected); new `108_nested_held_cown_call`
  (manifestation 4) and `109_reentrant_sibling_calls` (manifestation 1, combining the doc's
  `counter` example with `37`'s local-boc-var shape in one file). `go test -race -count=1 ./...`
  green; all 89 `TestRuntime` cases produce unchanged stdout, confirming the `.go` diffs in
  `37_local_boc_var`, `48_cown_if_branch_force`, and `52_transfer_cown_reentrant` are
  behavior-preserving simplifications, not regressions.

  Manifestation 2 (an escaping HOF closure invoked after its captured cowns are released) remains
  unreproduced and out of scope — see the plan doc's "Explicitly out of scope" section. Not filed
  as a separate ticket; revisit if/when a concrete repro surfaces.

### [x] YZC-0100 — Boc-typed field in a body-only singleton no longer dropped as a param ✓

  Ticket described a bug where `b #(String);` written as a bare body statement in a
  body-only singleton (`foo : { a String; b #(String); print(a); b() }`) parsed as
  `*ast.BocDecl{Body: nil}` and was silently skipped by the leading-param-collection loops,
  producing invalid Go (`undefined: b`). Verified 2026-09-24: all four cited call sites
  (`lowerBodyOnlySingleton`, `lowerLocalBodyBoc`, `lowerBocDeclAsLocal` in `internal/ir/lower.go`,
  and `sema.collectParams` in `internal/sema/analyzer.go`) already handle
  `*ast.BocDecl{Sig != nil, Body == nil}` as a param alongside `*ast.TypedDecl`. Rebuilt the
  exact repro from the ticket — compiles and runs correctly, `b` threaded through as
  `func() std.String`. No code change needed; closing as already fixed (fix landed under an
  earlier, unlinked ticket/commit).

### [x] YZC-0028 — Macros (`Macro` interface) — first slice ✓

  Thin end-to-end slice of the macro system (design: docs/Features/Macros.md,
  spec stub: spec/12-macros.md). A boc with `Schema : NamedConfig` and
  `run #(subject Boc, config NamedConfig, Boc)` is a macro; uppercase-keyed
  annotation entries (`Debug: {}`) trigger it.

  **Two-phase build**: macro packages are excluded from the app build and
  bootstrap-compiled (unwrapped, prelude prepended) to native executables at
  `target/macros/<pkg>/bin/macros`, cached on a source hash. During the main
  build, `expandMacros` runs before sema: it invokes each triggered macro as a
  subprocess and appends the parsed output to the subject boc literal.
  Progressive merge across multiple triggers; per-payload run cache.

  **Wire format**: Yz source (non-executable data subset) both directions —
  `yz/runtime/macrowire` encodes subject+config, decodes with the real parser;
  macro stdout is a raw boc body of generated slots.

  **Prelude**: `Boc { name, fields [Field], source }`, `Field { name, type }`,
  `NoConfig`, `generated(src)`, recursive `while` (sema's builtin while has no
  codegen backing).

  **Errors**: unknown macro, same-package, root-package macro, duplicate name,
  cycle (full chain), macro runtime failure, invalid output, config/schema
  mismatch. Cycle detection via expansion stack through recursive bootstrap
  (macro-on-macro annotations expand during bootstrap).

  **Enablers landed en route**: goSafeName (Go-keyword field names, golden
  102); multiline array/dict literals (`skipNewlines` in parseArrayOrDict);
  `std.NewArray[T]()` type arg for empty array literals; empty struct bocs
  emit as Go interfaces → NoConfig carries a dummy method; array-typed field
  declarations `name [Type]` (golden 103).

  **Array-typed fields** (`name [Type]`): `isTypedDeclStart` gained bracket
  lookahead — a TYPE_IDENT/GENERIC_IDENT directly inside `[]` marks a
  declaration, so `a[0]`/`a[i]` stay index expressions. The definite-assignment
  check (YZC-0034) was made field-precise via `Analyzer.structField`: it now
  fires only on declared data fields, not on methods reached through a
  non-struct path segment (`bag.names.at`). This let the macro prelude adopt
  the annotated-field form documented in spec 12.5.

  Tests: macrowire round-trips; scan/trigger/config table tests; expansion
  merge + sema on merged AST (via primed run cache, no subprocess);
  TestBootstrapDebugEndToEnd; TestMacros driver harness (debug_merge,
  unknown_macro, cycle, same_package, root_macro); examples/macro_debug.

  **Follow-ups (deferred)**:
  - Full Structural Reflection Boc API (methods, type_params, annotation slot, field-level annotations)
  - JSON / Derive / Validate std macros
  - Bare `` `Debug` `` trigger form (needs analyzeAnnotationBody exemption)
  - Expansion interleaved with inference (inferred field types, generated-constraint attribution, `q.Schema` subjects)
  - Serializing ShortDecl-default fields, methods, type params of the subject
  - Inline `Schema #(...)` config typing; non-scalar/defaulted config; full sema Schema validation
  - Mixed runtime+macro packages (macro dirs are currently compile-time only)
  - Prelude → stdlib source root (converges with YZC-0031); runtime backing for builtin `while`
  - `name.info` companion triggers; `TypedDecl`/`BocDecl` subjects
  - Structure-hash run caching independent of formatting; cache invalidation for macro-on-macro deps
  - Spec 12 full text (stub landed)

---

### [x] YZC-0098 — Self-scope associated type resolution + structural bound codegen ✓

  Three bugs fixed to unblock YZC-0028 (Macros):
  1. **Self-scope (sema)**: abstract type fields (`Schema #(bar String)`) in struct bodies
     are now registered in `currentScope` via `Define`, so later method signatures in the
     same body can reference those names without "undefined type" errors.
  2. **Bound interface return type (lowerer)**: `buildInterfaceDecl` now uses the field's
     own type as return (not `std.Unit`) when `bt == nil` (data field), so
     `_HasBarSchemaBound` correctly declares `Bar() std.String` instead of `Bar() std.Unit`.
  3. **Accessor methods (lowerer)**: `lowerStructBoc` now generates synchronous accessor
     methods (`Bar() T { return self.bar }`) for all data fields, enabling structs to
     satisfy bound interfaces that expose those fields as methods.
  4. **PDT member emit (lowerer)**: `lowerExpr` MemberExpr case detects PDT receivers and
     emits `MethodCall` (accessor) instead of `FieldAccess` for data fields, while keeping
     BocType members as `FieldAccess` (handled by `lowerCall`).
  Golden test: `101_assoc_type_data_field`.

---

### [x] YZC-0091 — Nested singleton codegen: sub-singleton struct with own methods ✓

  Lowercase boc with inner methods (`extra: { help #() {} }`) inside a
  singleton now lowers to a struct field (`extra *_utilsExtraBoc`) rather than
  a method. The outer singleton var is initialized with `extra: &_utilsExtraBoc{}`.
  Also fixed `injectIntoBocLiteral` to inject sub-directory files into the inner
  named boc (not the file wrapper), enabling the `utils.yz` + `utils/` coexistence
  pattern. Golden test: `100_nested_singleton`. Example promoted: `subdir_coexist`.

- [x] **[YZC-0076] Existential associated types: opaque-token / path-identity tracking** — closed, not implemented

  Original motivation was heterogeneous macro arrays with per-element schema
  validation, requiring runtime path-dependent types or first-class existentials.
  Macro dispatch changed to compile-time type name resolution (YZC-0059) —
  the compiler always has the concrete type in hand, so the problem never arises.
  Yz has associated types (YZC-0066) and structural compatibility but not runtime
  path-dependent types or first-class existential types.

- [x] **[YZC-0097] Annotation metadata contract for project and dependency configuration** *(replaces YZC-0041)*

  Defined the format for `project:` and `dependencies:` as passive annotation
  metadata in `project.info`. Lock file is Yz array syntax. `yz fetch` owns
  resolution and pinning; compiler never fetches. See
  [Dependencies](../Features/Dependencies.md).

- [x] **[YZC-0059] Design: macro interface interaction** — [resolved](../Questions/solved/Macro%20Interface%20Interaction%20Design.md)

  Settled annotation taxonomy: runtime metadata (typed boc, accessed via
  `value.annotation.field`), macro dispatch (uppercase type name in annotation
  body, `run #(Boc, Boc)`), and native extension (`GoSource`, hardcoded
  first-pass before type resolution). Conditional compilation, compiler
  directives, and ABI layout deferred to future work.

- [x] **[YZC-0022] Multiple source roots**

  `yzc build <project-dir> [extra-roots...]` — multiple positional source root
  directories, each contributing FQNs to the same namespace with its prefix
  stripped. First arg owns `target/`. Same-FQN same-name collision across roots
  is a compilation error. No implicit default root. Added `examples/multi_root/`.

- [~] **[YZC-0040] Smart Nesting / Namespace Flattening**

  `house/house.yz` flattens to `house.method`. Superseded by YZC-0085.

- [x] **[YZC-0093] Uppercase root file (`Foo.yz`) always-wrap: example + spec §9 clarification**

  Fixed `build.go` to set the correct `TokType` (`token.LookupIdent`) on the
  synthesized wrapper ident, so uppercase file names (e.g. `Pet.yz`) produce a
  `StructType` in sema rather than a `BocType`. Added `examples/root_type/`
  with `Pet.yz` + `main.yz` as a conformance test. Updated spec §9 Invariant 1
  with notes on uppercase files and explicit same-named inner boc files.

- [x] **[YZC-0092] Always-wrap root files; `main()` as explicit entry invocation**

  Every `.yz` file's content is wrapped in a `ShortDecl` named after the file
  (`IsFileWrapper=true` in `build.go`). When the wrapper contains an explicit
  same-named inner boc (e.g. `main: {}` inside `main.yz`), the lowerer unwraps
  it so inner declarations become package-level items. Files without an inner boc
  (root_wrap pattern) keep the wrapper as the singleton body. Cross-file type
  resolution re-registers the inner same-named symbol via sema's
  `fileWrapperScopes` map. All examples consolidated into single files.

- [x] **[YZC-0021] Directory and file bocs**

  Files in sub-directories are auto-wrapped in a boc named after the file
  before analysis (`build.go` `compilePackageDir`). `ledger/ledger.yz` content
  becomes `ledger: { ... }`, making FQN `ledger.ledger` accessible from the
  parent package. Root files without an explicit same-name top-level boc are
  also auto-wrapped (`world.yz` with free-floating code → callable as `world()`).
  Implements spec §9 Invariants 1+2.

- [x] **[YZC-0089] Invariant 5: `foo.yz` + `foo/` coexistence — loader merge**

  Loader merge implemented in `build.go` `compileProject`: detects root-level
  `foo.yz` + `foo/` pairs, injects wrapped sub-directory declarations into the
  root boc literal, removes `foo/` from separate-package compilation.
  Sema now resolves `foo.bar` correctly after the merge.
  Nested singleton codegen blocker extracted to YZC-0091.
  Test: `examples/_wip/subdir_coexist` — promoted once YZC-0091 lands.

---

## Bugs

- [x] **[YZC-0001] Variants broken**

  variants were not updated for the BOC model; see `examples/variants`

- [x] **[YZC-0003] Assigning Unit-returning boc to variable**

  `a : foo()` where `foo` returns Unit should be a sema error; detect in sema; add error golden test

- [x] **[YZC-0004] Top-level boc callable as function**

  implemented: `lowerCall` and `isBocMethodCall` extended for plain body singletons → `Foo.Call(args)`, and structured singletons → `Foo.Call(args)`. Golden test 55.

- [~] **[YZC-0005] Double return with sleep**

  `foo: { time.sleep(1); 1 }` emits two return statements — not reproducible as of BOC work; superseded by YZC-0035.

- [x] **[YZC-0006] Standalone boc invocation**

  resolved by YZC-0004: `p()` lowers to `P.Call()`. Golden test 56.

- [x] **[YZC-0007] Unused variables in generated Go**

  `emitBodyStmts` pre-scans via `usedNames`; emits `_ = varName` after any unused `DeclStmt`. Golden test 54.

- [x] **[YZC-0048] Flaky test 51 — concurrent output ordering**

  test 51 had wrong ordering expectation; deleted `.output` sidecar. Golden source-diff test still passes.

- [x] **[YZC-0035] Sema does not check boc body return type against declared output**

  when a boc declares a non-Unit output but the body returns Unit, sema accepted it silently; fix: verify inferred body return type matches declared output.

---

## Language Features

- [x] **[YZC-0034] Definite assignment analysis (phase 1 replaced by YZC-0051)**

  `checkStructConstructorArgs` removed; replaced by YZC-0051.

- [x] **[YZC-0049] Lowerer: singleton boc params not emitted**

  leading TypedDecl-no-value elements in `lowerBodyOnlySingleton` now emitted as `Call(a std.T, ...)` params.

- [x] **[YZC-0051] CFG-based field definite-assignment**

  `FieldInitState` in `sema/definite_assign.go` tracks field init on all control-flow paths. Error tests 13 (updated) and 14 (new).

- [x] **[YZC-0052] Codegen "fill in later" — wrong arity on `NewBar()`**

  zero-arg constructor emits `&Bar{}` instead of `NewBar()`. Golden test 62. Depends on: YZC-0049.

- [x] **[YZC-0053] CFG check at boc-boundary crossing**

  `analyzeCall` checks all required fields of struct-typed args are assigned before the call. Error test 15.

- [x] **[YZC-0054] CFG: multi-level field access not tracked**

  `FieldInitState` now uses dotted string keys (`"inner.field"`). `markAssigned` marks all prefixes; `isAssigned` checks all prefixes. `memberPath` helper extracts root var + full dotted path from nested `MemberExpr`. Error test 18.

- [x] **[YZC-0055] CFG: variable aliasing defeats tracking**

  `c : b` now clones field-init state from source var. Error test 16.

- [x] **[YZC-0056] CFG: variant type construction skipped**

  no fix needed: direct variant field access outside `match` is already a sema error.

- [x] **[YZC-0063] Single-arm non-exhaustive match**

  `p match Constructor` (Bool form) and `p match Constructor => { body }` (narrowing form). `InfixMatchExpr` AST node, `VariantTestExpr` IR node. Golden test 64.

- [x] **[YZC-0065] Type-directed variant constructor disambiguation**

  `Symbol.Alternatives` stores all options; `expectedType` propagated inward; qualified form `Shape.Circle(5)` via `fieldType` variant namespace lookup. Golden test 65, error test 17.

- [x] **[YZC-0010] HOF iteration + cown happens-before**

  `.filter`, `.each` as sync Go closures. Golden test 27.

- [x] **[YZC-0036] While loop yield and external caller interleaving**

  BocDecl singletons use `std.Schedule`; recursive self-calls marked `IsRecursive`.

- [x] **[YZC-0011] Named arguments in constructor calls**

  `lowerStructArgs` reorders by field declaration order; `lowerNamedArgs` for BocDecl calls. Golden test 59.

- [x] **[YZC-0012] Multiple return values**

  `x, y = swap(x, y)` — multi-assign LHS. Multiple trailing non-Unit expressions from a boc body produce a `_<name>BocResult` plain struct; call sites Force() the thunk and destructure into individual variables. Golden 91.

- [x] **[YZC-0015] Non-word boc names**

  `balance+= #(amount Int) { ... }` — parser accepts `NON_WORD` token and maps to Go-safe name.

- [x] **[YZC-0018] Bool methods `&&` / `||`**

  `Bool.Ampamp` / `Bool.Pipepipe` in yzrt. Golden test 53.

- [x] **[YZC-0020] Compiler homoiconic dump — backtick interpolation**

  backtick inside a string triggers homoiconic representation. Golden test 60.

- [x] **[YZC-0037] Decimal type end-to-end**

  `std.Decimal` with arithmetic, comparisons, `to_str`. Golden test 58.

- [x] **[YZC-0038] `Result(T,E)` type**

  Implemented as user-level Yz code (no compiler built-in needed). Fixed the general sum-type
  issue: when a generic variant constructor doesn't constrain all parent type params (e.g.
  `Err(error E)` in `Result[T,E]` — `T` is unconstrained), the lowerer now emits explicit Go
  type args (`NewResultErr[std.Int, std.String](...)`). Sema fills in unbound type params from
  the call site's `expectedType` (TypedDecl annotation). Golden test 86.

- [x] **[YZC-0043] Captured variable reference semantics**

  Decision: always reference capture. Bocs are reference types; Go closures capture by reference. No copy semantics, no implementation work needed.

- [x] **[YZC-0045] Default values in type-only boc declarations (interfaces)**

  Struct field defaults (`next: Option.None()`) implemented: `DefaultExpr ast.Expr` stored in
  `StructField`; lowerer emits the default expression when field is omitted from a constructor
  call. Interface-level defaults (`Greeter #(name String = "Alice")`) deferred; depends on YZC-0011.

- [x] **[YZC-0046] `${}` interpolation requires `to_str`**

  sema checks for `to_str #(String)` on the interpolated type. Depends on: YZC-0020.

- [x] **[YZC-0078] `print` should require `String`; use `` "`x`" `` for debug output**

  Currently `print(a)` accepts any value and calls `Stringify` (homoiconic `String()` method).
  This conflates two distinct intents:

  - **Display**: `print("${a}")` — user-facing output; requires `to_str #(String)` on the type
  - **Debug**: `print("`a`")` — homoiconic structural dump; uses `String()`, no `to_str` needed

  `print(a)` silently falls through to the debug path, making it easy to accidentally ship
  debug output. The fix: restrict `print` to `String` only; `print(a)` where `a` is not a
  `String` becomes a sema error with message _"print requires String; use \"`a`\" for debug
  output or \"${a}\" for display output"_.

  Design decision:  `print` should be a regular Yz boc with the signature:
  `print #(String, nl:true)` // new line defaults to true
   that enforces the constraint naturally. 
  

  Current behaviour to preserve:
  - `print("hello")` — valid ✓
  - `print("${a}")` — valid when `a` has `to_str` ✓
  - `` print("`a`") `` — valid; always works ✓
  - `print(a)` — currently valid; should become a sema error after this ticket: a is not a string

- [x] **[YZC-0047] Cycle detection in homoiconic `Stringify`** ✓

  - [x] Runtime — per-goroutine visited set in `Stringify`/`StringifyRepr` via `sync.Map`
        keyed on `(goroutineID, ptr)`; cyclic references print as `TypeName(...)`
  - [x] Runtime — nil pointer guard in both functions (interface-wrapped nil no longer panics)
  - [x] Unit tests — self-cycle, indirect cycle, linear chain (no false positive), concurrent
        same-pointer (four tests in `runtime/rt/rt_test.go`)
  - [x] Golden test 84 — cyclic linked list via locally-declared `Option` variant; `b.next =
        Option.Some(a)` creates a cycle; `print(a)` emits `Node(..., Node(..., Node(...)))` ✓

- [x] **[YZC-0077] Recursive struct types: cycle guard in `IsCompatibleWith` + sema support** ✓

  - [x] Sema — pointer equality check `if t == u { return true }` at top of `*StructType`
        case in `IsCompatibleWith`; breaks infinite recursion without changing the interface
  - [x] (No lowerer/codegen change needed — struct fields of struct type already emit as `*Node`)
  - [x] Golden test 83 — `Node: { value Int; next Node }` + function over it compiles and runs

- [x] **[YZC-0061] Structured singleton: TypedDecl-with-value field missing `self.`**

  `collectFieldNames` gating removed. Golden test 63.

- [x] **[YZC-0017] Dict optional access**

  **Invariant:** For `d [K:V]`, `d[k]` returns `Option(V)` and `d[k] = v` takes `V`. The `V` inside `Option(V)` is the same type parameter — all constraints on `V` in the declaration carry through unchanged.

- [x] **[YZC-0087] Dict assignment syntax: `d["key"] = value`**

  The compiler currently accepts `d["key":value]` (key:value pair notation). Replace with standard assignment syntax `d[key] = value` to match user expectations and free up the oddness budget. Feature doc updated.

---

## Infrastructure

- [x] **[YZC-0033] Compiler deep review against settled spec**

  all four sub-items resolved: BOC singletons, `foo.param` accessible after call, error messages say "returns nothing", all bocs serialized through cown.

- [x] **[YZC-0032] Rename `BocWithSig` → `BocDecl`**

  done throughout AST, sema, lowerer, and spec/02.

- [x] **[YZC-0002] Cross-package support**

  Fixed: `isSingletonExport` in lowerer now handles `StructType{IsSingleton:true}` exports,
  resolving `pkg.singleton.method()` calls correctly. Example promoted to `examples/cross_pkg/`.

- [x] **[YZC-0057] Cyclic / mutually-recursive type declarations**

  two-pass sema: collect all top-level type names first, then resolve field types.
  Implemented: `AnalyzeFile` first pass pre-registers stubs; `analyzeStructBoc` reuses
  stub pointer so forward/mutual refs stay valid. Golden test: `66_forward_type_ref.yz`.

---

## Major Features

### [x] YZC-0025 — Annotations: content is a boc body ✓

Annotation delimiter stays backtick; content is full Yz syntax, parsed and type-checked, never executed. Intersection with Native annotations (YZC-0058).

- [x] AST — `Annotation` holds `*BocLiteral`; `BocLiteral.Annotation *Annotation`
- [x] Lexer — `ANNOTATION` token type; `scanAnnotation()` scans backtick-delimited content
- [x] Parser — sub-parser re-lexes and re-parses annotation content as boc body
- [x] Sema — traverses annotation body elements for type checking
- [~] Codegen — deferred to YZC-0088; depends on macro system (YZC-0028) to define what "declaration metadata" means
- [x] Spec 01 — interpolation restrictions documented (§1.14)

### [x] YZC-0026 — Generics: Explicit Constraint Declaration ✓

`thing T Talker` declares `T` must implement `Talker`; additive with inference.
Multiple constraints supported: `T Talker Serializable`.

- [x] Parser — `T Constraint` optional suffix after single-uppercase type param; `parseConstraintList` collects trailing TYPE_IDENTs; new `TypeParamDecl` AST node for body-context form (`V Talker` as a statement)
- [x] Sema — `StructType.ExplicitConstraints map[string][]string`; constraints stored from both `TypeParamDecl` (body) and `BocParam.Constraints` (signature); pre-scan updated for `TypeParamDecl`; abstract method return types now correctly propagated from signature when body is nil
- [x] IR — `StructDecl.ExplicitConstraints`; lowerer propagates from sema; `isVariantBoc`/`lowerVariantBoc` accept `TypeParamDecl` elements
- [x] Codegen — `buildTypeParamConstraints` emits `[V Talker]` (single), `[V interface{A;B}]` (multiple), or `[V any]` (none); replaces inline loop in both struct and variant paths
- [x] Golden test 76 — `Box[V Describable]` + `Animal` satisfying `Describable`
- [ ] Spec 04 — update

### [x] YZC-0070 — Anonymous boc literal as structural interface value ✓

A boc literal with inner boc-valued fields (`{ describe: { "a boc" } }`) should satisfy
a structural interface constraint at the call site.

- [x] Sema — type boc literals with inner boc fields as anonymous `StructType`
- [x] Lowerer — emit anonymous Go struct type + methods; collect as `anonDecls`
- [x] Golden test 88 — anonymous boc literal satisfying interface constraint

### [x] YZC-0072 — Inline anonymous interface constraint in type params: `V #(method #(T))` ✓

- [x] AST — `TypeParamDecl.InlineConstraint *ast.BocTypeExpr`
- [x] Parser — detect `GENERIC_IDENT HASH` before `isBocDeclStart`; route to `parseInlineConstraintTypeParam`
- [x] Sema — `storeInlineConstraint` synthesises `_StructParamConstraint` at file scope; stored in `ExplicitConstraints`
- [x] Lowerer — `emitSyntheticInterface` emits `InterfaceDecl` for synthetic names before the struct
- [x] Golden test 78 — `V #(method #(T))` inline constraint used and satisfied
- [ ] Spec 04 — document inline constraint syntax

### [x] YZC-0071 — Implicit constraint synthesis for type params used in method params ✓

- [x] Fix interface classification: structs with method bodies are not interfaces
- [x] Fix constraint recording: `ExplicitConstraints` updated in both sema and IR
- [x] Fix return type: `findInterfaceMethodReturnType` infers concrete return type from matching interface
- [x] Golden test 79 — `Wrapper[V Holer]` inferred from `value.hola()` in method param

### [x] YZC-0073 — Synthesize anonymous interface constraint when no named interface in scope ✓

- [x] Sema — `synthesizeConstraints`: generates `_StructVConstraint` `StructType` for non-builtin methods not matched by named interface
- [x] Sema — registers synthesized interface in file scope; adds to `ExplicitConstraints`
- [x] Lowerer — `emitSyntheticInterface` already handles `_`-prefixed names; no lowerer change needed
- [x] Golden test 80 — synthesized constraint (no named interface in scope)

### [x] YZC-0075 — Existential associated types: implicit erasure (superseded by YZC-0079)

All checklist items completed; approach replaced by YZC-0079 which uses structural bound-checking instead of existential rejection.

- [x] Sema — detect when a path-dependent type's root is an abstract (interface) binding rather than a concrete struct; mark as existential
- [x] Sema — allow method calls on existential `g.Node` when `Node` has a YZC-0074 bound
- [x] Sema — error at the use site when an existential `g.Node` is used in a position that requires a concrete type
- [x] Conformance tests — golden 87 (constrained method call allowed), error 22 (existential violation)

### [x] YZC-0079 — Associated type call-site check: bound-check instead of existential rejection ✓

Replaces YZC-0075. Structural bound-checking: any value satisfying the bound is a valid `g.Node`.

- [x] Revert YZC-0075 existential rejection in `analyzeCall`
- [x] Add bound-compatibility check: when `g` is abstract and `Node` has a bound, verify arg satisfies the bound
- [x] Updated conformance tests: error 22 now tests bound mismatch; golden 87 shows both concrete and abstract `g` working

### [x] YZC-0074 — Constrained associated types ✓

- [x] Sema — `StructField.Bound Type` stores the constraint; `buildAssocTypeBound` creates synthetic `_GraphNodeBound` interface from inline params; `TypeParamDecl` with TYPE_IDENT name handles `Node Sizer` form
- [x] Sema — bind site check in `analyzeCall` (YZC-0074 error) + `IsCompatibleWith` check in `StructType`
- [x] Sema — `fieldType` PathDependentType case returns bound interface so method calls type-check in bodies
- [x] Parser — `TYPE_IDENT + TYPE_IDENT` case routes to `parseTypeParamDecl`; preserves actual token type
- [x] Lowerer — `resolvePDTGoType` emits bound interface as Go type; `isBocMethodCall` extended for PDT-typed values; `lowerStructBoc` emits synthetic interfaces before the containing interface
- [x] Error test 21 — bind site violation: concrete type missing required method
- [x] Golden test 82 — function body calls `node.label()` via constrained `g.Node`; output `1,2`

### [x] YZC-0027 — `:` as Type Alias ✓

- [x] Sema — `analyzeShortDecl` already registers `Bar` with `*StructType{Name:"Foo"}`; no parser change needed
- [x] IR — `TypeAliasDecl{Name, Target}` added
- [x] Lowerer — `lowerTopShortDecl` detects type alias; constructor calls use `st.Name` (not callee id)
- [x] Codegen — emits `type Name = Target`
- [x] Golden test 81 — `Bar: Foo`; both `Foo(...)` and `Bar(...)` constructors work
- [x] Generic instantiation (`StringList : List(String)`) — done in YZC-0084

### [x] YZC-0066 — Associated Types: `#()` metatype, T fields, type aliases, call-site unification ✓

- [x] Sema — `#()` recognized as metatype; bare GENERIC_IDENT field given implicit `#()` type
- [x] Sema — type fields in constructors (`List(Int)` binds `T = Int`) — Go inference handles monomorphization
- [x] Sema — `g.Node` in type position resolves when `g`'s concrete type is statically known
- [x] Sema — type variable inference: unify GENERIC_IDENT against call-site argument types (`GenericInstType`)
- [x] `Node : User` inside a boc body treated as type alias (IsTypeField), not value alias
- [x] Golden tests: 68 (type alias), 69 (implicit TypeParams), 70 (path-dependent), 71 (type var unification)
- [ ] Spec 04 — generics section; Spec 05 — associated types section

### [x] YZC-0067 — Emit Go interfaces for structural Yz types ✓

- [x] Codegen — emit `type Name interface { ... }` for `IsInterface=true` structs instead of `type Name struct { ... }`
- [x] Codegen — emit Go interface methods (no receiver, no `std.Cown` embed)
- [x] Lowerer — when a param type is an interface, pass the arg directly (no pointer wrapping)
- [x] Sema — extend `IsInterface` detection: a boc type with a mix of abstract type fields (`Node #()`) and method fields should also be treated as an interface
- [x] Golden test: Graph/SocialGraph/process — `process(sg, u)` compiles in Go with `sg *SocialGraph` satisfying `Graph` interface
- [x] Verify existing `IsInterface` golden tests (structural typing tests) still pass

### [x] YZC-0068 — GoStore type mismatch for path-dependent return types ✓

- [x] Add `GoStoreAny[T any]` to `compiler/runtime/rt/core.go`
- [x] Codegen — emit `GoStoreAny` when `GoStore` has a `*Thunk[any]` source and concrete `*T` dest
- [x] Golden test 73 updated; end-to-end compilation verified

### [x] YZC-0069 — Call-site type variable unification (Phase C generics) ✓

- [x] `unifyTypes(formal, actual, bindings)` already in sema — handles GenericType/ArrayType/BocType/GenericInstType
- [x] `substituteType(t, bindings)` already in sema — mirrors unify structurally
- [x] Two-pass unification already wired in `analyzeCall` (boc-literal args produce a BocType, unifyTypes handles BocType returns)
- [x] Constructor calls: `analyzeCall` for `*StructType` with TypeParams now infers concrete type args and returns `GenericInstType{Name,[concreteArgs]}`
- [x] `fieldType` extended with `*GenericInstType` case: looks up base struct, builds subst TypeParams→TypeArgs, returns substituted field type
- [x] `isBocMethodCall` in lowerer extended to recognise `GenericInstType` as struct-like
- [x] GoStore and method-body paths use `goTypeForVar` (with `"any"` fallback) instead of `goType`
- [x] Golden test 74 (`74_phase_c_generic_hof.yz`): `transform` + `unwrap(Box(...))` — both result vars typed concretely

### [x] YZC-0029 — Remove `mix`: runtime + spec — PARTIALLY COMPLETE

Compiler removal done.

- [x] Lexer, Parser, Sema, Lowering/Codegen, Golden tests — done
- [x] Spec 09 — remove `mix`; document `Mix` compile implementation

### [x] YZC-0030 — Path-Dependent Types: abstract `g.Node` resolution ✓

- [x] Sema — `g.Node` in type position when `g` has an abstract/interface type — PathDependentType returned by resolveTypeExpr; call-site check in analyzeCall
- [x] Sema — enforce `g1.Node` and `g2.Node` are distinct types even when both satisfy `Graph` — error test 20
- [x] Lowerer — sema substitutes concrete return type at call site; goTypeForVar uses resolved *StructType
- [x] Golden test: Graph/SocialGraph/accept — test 72 passes; *SocialGraph satisfies Graph interface

### [x] YZC-0081 — Singleton-outer nested type factory ✓

- [x] Sema: recognize uppercase struct-literal inside singleton as nested type definition
- [x] Sema: give it a scoped name (`singleton.Type`), register as a `StructType` in scope
- [x] Lowerer: emit nested type as package-level `StructDecl`; singleton field becomes the constructor
- [x] Field access `room.Window(...)` → constructor call on the nested Go struct
- [x] Golden test 90: `room: { Window: { size Int } }` + `room.Window(size: 3)` compiles and runs

### [x] YZC-0083 — Spec consolidation ✓

- [x] Spec 04 — generics: document explicit constraints (YZC-0026), type params, generic instantiation
- [x] Spec 04 — inline anonymous constraint syntax `V #(method #(T))` (YZC-0072)
- [x] Spec 04/05 — associated types: `#()` metatype, type aliases, call-site unification (YZC-0066)
- [x] Spec 04 — type alias `Name : SomeType` (YZC-0027)
- [x] Spec 03 — multi-variable short declaration `x, y : swap(...)`
- [x] Spec 04 — nested type declarations (singleton-outer, struct-outer) (YZC-0081/0082)
- [x] Spec 04 — struct field defaults (YZC-0045), recursive struct types (YZC-0077)
- [x] Spec 04/05 — constrained associated types + abstract g.Node resolution (YZC-0074/0079)

### [x] YZC-0085 — Module system design: file/dir invariants, `name.info` companion ✓

- [x] `docs/Features/Smart Nesting and Namespace Flattening.md` → move to `Replaced features/`
- [x] `docs/Features/Annotations.md` (was `Info strings.md`) — two declaration forms
- [x] `docs/Features/Code organization.md` → rewrite around these invariants
- [x] `spec/09-modules-and-organization.md` → rewrite
- [x] `docs/Features/Macros.md` (was `Compile Time Bocs.md`) — macro catalogue
- [x] New: `docs/Features/Macros/` subdir with individual macro docs

### [x] YZC-0080 — Uniform boc literal typing: one structural type derived from elements ✓

Every `*ast.BocLiteral` node now receives `BocLiteralType{Fields, Returns}`. Use-site dispatch replaces content-based classification. Deleted `hasInnerBocsOrMethods`, `bocLitHasParams`, `anonBocCache`. `DeriveInterface()` and `bocParamsToFields` added. Branch `yzc-0080-uniform-boc-literal-typing`.

### [x] YZC-0090 — Multi-return for methods on singleton bocs ✓

`stats: { swap: { a String; b String; b; a } }` → `stats.swap("x","y")` now returns a result struct. Extended `lowerMethod` to detect `len(BocType.Returns) > 1`, generate `_RecvNameResult` struct, and post-process the ThunkExpr body via `fixMethodMultiReturnBody`. Golden test 99.

### [x] YZC-0086 — Rename: infostring → annotation, compile-time boc → macro, `_name.yz` → `name.info` ✓

- [x] `docs/Features/Info strings.md` → `docs/Features/Annotations.md`
- [x] `docs/Features/Compile Time Bocs.md` → `docs/Features/Macros.md`
- [x] `docs/Features/Compile Time Bocs/` → `docs/Features/Macros/`
- [x] `spec/09-modules-and-organization.md` — invariant 5
- [x] `spec/01-lexical-structure.md` — backtick comment
- [x] `docs/Features/Code organization.md` — invariant table
- [x] `docs/Questions/` — terminology updates
- [x] `compiler/internal/ast/ast.go` — `InfoString` → `Annotation`
- [x] `compiler/internal/parser/parser.go` — function/var renames
- [x] `compiler/internal/sema/analyzer.go` — case arm renames
