---
# OKF v0.3
type: feature
generated: { by: "oscarryz", at: 2023-12-06T20:13:02-06:00 }
sources:
  - id: bocs
    resource: /docs/Features/Bocs.md
    title: "Bocs"
    author: oscarryz
  - id: dining-philosophers
    resource: https://en.wikipedia.org/wiki/Dining_philosophers_problem
    title: "Dining philosophers problem"
  - id: dining-example
    resource: /docs/Examples/Yz%20-%20Dining%20Philosophers.md
    title: "Yz - Dining Philosophers"
    author: oscarryz
  - id: boc-paper
    resource: https://marioskogias.github.io/docs/boc.pdf
    title: "When Concurrency Matters: Behaviour-Oriented Concurrency (Cheeseman et al., 2023)"
  - id: ticket-0124
    resource: /docs/Implementation/tickets/YZC-0124.md
    title: "YZC-0124: boc body is not atomic across inner calls"
    author: oscarryz
  - id: while-loop
    resource: /docs/Questions/solved/While%20loop%20yield%20and%20external%20caller%20interleaving.md
    title: "YZC-0036: while loop yield and external caller interleaving"
    author: oscarryz
---
#feature 
# Yz Concurrency

## Overview

Yz is concurrent by default and is the only model. Every block of code ([boc](Bocs.md)) invocation runs concurrently, lock free, data race free and in a deterministic way. There are no language constructs to drive concurrency like locks, threads, channels nor `async`/`await` annotations. The runtime handles synchronization automatically and the compiler optimizes away overhead in the common case.

---

## Concurrency Model

### Concurrent Resources

Every value in Yz — whether a simple integer, or a complex object — is
implicitly a protected concurrent resource. A resource is either **available** or
**acquired**. Only one running boc can acquire a resource at a time. When a resource is acquired,
all other bocs that need it wait in a queue.



### Every Invocation Is Concurrent

When you invoke a boc, you are scheduling an asynchronous unit of work that will run
when it has acquired all the resources it needs. Crucially, **all required resources are
acquired atomically** — a running boc either gets all of them at once, or waits until
it can. There is no partial acquisition.

What an invocation needs includes everything used by the closures passed to it.

An invocation never pauses the boc that makes it. It is queued, and the next line runs. This is true
for native functions too: `time.sleep(10)` does not delay the line after it.

```js
transfer(src, dst, 100)   // acquires src and dst atomically before running
check_balance(src)        // waits if src is already acquired
```

### Happens-Before Ordering

The runtime guarantees that if two invocations share at least one resource, the one
spawned earlier always runs first.

```js
transfer(s1, s2)     // acquires {s1, s2}
check_balance(s1)    // must wait — s1 is taken by transfer
```

`check_balance` will always see the result of `transfer`. No explicit synchronisation
needed.

Invocations that share **no** resources have no ordering constraint and run freely
concurrently:

```js
transfer(s1, s2)    // acquires {s1, s2}
transfer(s3, s4)    // acquires {s3, s4} — runs in parallel with the first
```

---

### Ending and Completing

A boc has two separate end points:

- **Its body ends.** Its resources are released, and the next invocation in the queue can run.
- **It completes.** Its body has ended and everything it invoked has completed.

A boc that has not completed can still be queued on. Below, `inner` needs `outer`, and gets it as soon
as `outer`'s body ends:

```js
outer : {
    done: false
    inner : { print(done) }
    inner()        // queued on outer, does not run yet
    done = true    // runs immediately
}                  // body ends → inner runs and prints true → outer completes
```

---

## Safety Guarantees

The model provides four guarantees by design:

**Data-race freedom** — each resource is isolated and only one running boc holds it at a
time. Two invocations can never concurrently mutate the same state.

**Deadlock freedom** — because all resources are acquired atomically, the circular waiting
that causes deadlock cannot take place. There is no "acquire one resource, then wait for
another." An invocation that needs a value that is not ready gives up its resources until it is.

**Determinism** — invocations made by the same boc that share a resource always run in the order
they were written. Invocations from different bocs run in the order they were queued, except that
one still waiting for a value lets the others go first.

**Structured concurrency** — a boc does not complete until all invocations it spawned
have completed, even if return values have already been delivered to the caller.
See [Structured Concurrency](#structured-concurrency) below.

---

## Performance

An **uncontended resource** — one with no other waiters — is acquired instantly. The queue
exists but is empty, so acquisition is a single atomic operation with no waiting.

 The runtime figures out what can run in parallel.

---

## Return Values

When you invoke a boc, it gets scheduled to run as soon as its resources are acquired and a placeholder (a thunk) is returned to the caller.
The placeholder resolves when the invocation completes. Only the code that actually uses the value waits for it, typically at an I/O boundary.
Passing a placeholder along or calling a method on it returns another placeholder and waits for nothing.

```js
u User = load("user:123")   // load scheduled to run immediately
other()                      // runs immediately, load still in progress
print(u)                     // prints when load completes
more()                       // runs immediately, does not wait for print
```

The type of `u` is always the declared return type — `User` in this case, not a
 wrapper type like `Future[User]` or `Promise[User]`. 

```js
load #(id String, User)   // returns User — always
```

The synchronization is transparent. You write sequential-looking code and the runtime handles
the interleaving.

This extends to boc calls that share resources with the caller. The return value is still
just the declared type — the runtime manages the ordering:

```js
balance #(acc Account) { acc.balance }

report #(acc Account) {
    b: balance(acc)      // b is Int — same resource, no special handling needed
    print("balance: ${b}")
}
```

### Using a Value That Is Not Ready

An invocation that needs a value that is not ready steps aside. Other bocs may use its resources in
the meantime, but later lines of the same boc that share a resource with it stay behind it:

```js
close_month: {
    ok: audit.approve()
    ok ? { balance = balance - 30 }, { }      // waits for ok, holds nothing meanwhile
    print("balance: ${balance}")              // uses balance: always runs after the line above
    notify()                                  // shares nothing: runs immediately
}
```

Another boc may use `balance` between `approve` and the write.

### Parameters of a Shared Boc

Parameters are fields, so calling a singleton again replaces them. An invocation that stepped aside
may then see the later call's parameters. When each call needs its own values, give each its own
instance:

```js
Withdrawal: {
    amount Int
    run: {
        ok: audit.approve(amount)
        ok ? { account.balance = account.balance - amount }, { }
    }
}
account: {
    balance: 100
    withdraw #(amount Int) { Withdrawal(amount).run() }   // each call has its own amount
}
```

Another `Withdrawal` may still change the balance while this one waits for `ok`. To keep the two steps
together, `run` can assign a placeholder, so the next reader builds on this result:

```js
run: {
    ok: audit.approve(amount)
    before: account.balance
    account.balance = ok ? { before - amount }, { before }   // nothing waits
}
```

This needs the instance too: in a singleton, a second call would replace `before`.

### Reading a Field

Reading a field from another boc is an invocation like any other: it queues for the field's owner and
reads on its turn. It does not wait for the owner to complete. To wait for that, use the value the
invocation returns.

### Printing

`print` is a shared resource, so two prints in the same boc always appear in the order written, even if
the second value is ready first. Prints made by different bocs appear as their values become ready.

---

## Structured Concurrency

A boc does not complete until **all invocations it spawned have completed**, even if
those invocations were spawned indirectly or if all return values have already been
delivered to the caller.

```js
outer : {
    done: false
    inner : { time.sleep(10) }
    inner()       // starts, does not pause outer
    done = true   // assigned immediately
    done
}
v: outer()
print("outer done ${v}")   // prints after 10 seconds: outer completes only when inner does
```

The lifetime of every invocation is bounded by the boc that spawned it. Child
invocations cannot outlive their parent scope. This prevents fire-and-forget tasks that
leak resources, propagate errors silently, or produce results no one is listening to.

### Return Values Do Not Close Child Scopes

What the caller receives is the placeholder, not the finished value. Receiving it does not
close the child's scope. Any work still running inside that child continues, and the parent
waits for it:

```js
main : {
    result : compute()   // compute starts, placeholder returned
    print(result)        // main moves on; this prints when compute completes
                         // main does NOT complete while compute has children still running
}                        // main exits only when all descendants are done
```
> _Note: Structured concurrency contexts for grouping and cancelling related invocations are under design._

---

## Scheduling And Concurrency

The ordering guarantee is determined by **invocation order and value overlap**. The
programmer controls concurrency by controlling when invocations are spawned.

Consider four dining philosophers[^dining-philosophers] each needing two forks (a Yz version is in [Yz - Dining Philosophers](/docs/Examples/Yz%20-%20Dining%20Philosophers.md)):

```js
// Sequential — each invocation shares a fork `f1..f4` with the next, forced into a chain
eat(f1, f2)
eat(f2, f3)   // waits for first  (shares f2)
eat(f3, f4)   // waits for second (shares f3)
eat(f4, f1)   // waits for third  (shares f4)

// Parallel — non-overlapping pairs spawned first
eat(f1, f2)   // runs in parallel...
eat(f3, f4)   // ...with this
eat(f2, f3)   // waits for both above
eat(f4, f1)   // waits for both above
```

The second schedule runs two invocations in parallel in the first phase and two in the
second.

> **Incorrect scheduling hurts performance but never correctness.** The program is
> always data-race free and deadlock free regardless of invocation order.

### Happens-before is transitive through nested calls

Ordering propagates through the resource queue. If `main` calls `foo(x)` twice, the
second call waits for the first — and for anything the first `foo` queued on `x`:

```js
main: {
    foo(x)   // (1)  acquires x
    foo(x)   // (2)  queued behind (1)
    foo(y)   // (3)  acquires y — runs in parallel with (1) and (2)
}
```

If `foo` itself makes inner calls on the same resource, those inner calls run before
the second `foo(x)` in `main` gets its turn:

```js
foo : {
    x Bar
    bar(x)       // (1)a — same resource, queued inside foo (1)
    bar(Bar())   // (1)b — fresh Bar() instance, uncontested, runs in parallel
}
```


---

## Producer-Consumer

Because every value is protected and every access goes through a queue,
producer-consumer communication falls out of the model naturally.

A producer writing to a shared array and a consumer reading from it are automatically
ordered:

```js
boring : {
    m String
    messages : [String]()     // `messages` acts as the synchronization resource
    next : { messages.pop() } 

    i : 1
    tick : true
    pause : { time.sleep(1); true }  // true, one second later
    // while's body is a boc — each iteration is a separate invocation
    while({ tick }, {              // ─┐ holding resource for this iteration
        messages.push("${m} ${i}") //  │ next() is queued, waiting...
        i = i + 1                  //  │
        tick = pause()             //  │ the next iteration waits for this value
    })                             // ─┘ resource released → next() runs → boring re-acquires
}

main : {
    boring("sync")             // spawns boring — boring gets the resource first
    5.times().do({
        print(boring.next())   // waits for boring to release, then pops
    })
}
```

`boring` is spawned before any `boring.next()` call, so it is first in the resource
queue and writes at least once before `main` can read. After that the two run
concurrently — since messages accumulate in an array, no write is lost even if boring
laps the consumer.

`while` does not wait for its body to complete; it waits only for its condition's value. That is why
the pause is in `tick`: a `time.sleep(1)` in the body would not slow the loop down. In a server the
condition waits for a client, and each client gets its own handler that the loop does not wait for:

```js
while({ client = accept(); client.is_open() }, {
    Handler(client).run()
})
```

`while` is implemented as a recursive boc — each iteration is a separate invocation
that schedules the next one at the tail of the queue, naturally releasing the resource
between turns and letting `next()` interleave without any explicit signalling.

```
  main                          boring
    |                             |
    |------ boring("sync") ------>| boring acquires the resource first
    |                             |
    |                             | push("sync 1")
    | boring.next() - - - - - - ->| tick = pause()
    |          waiting            |
    |<------ releases resource ---|
    |    pops → print("sync 1")   |
    |                             | push("sync 2")
    | boring.next() - - - - - - ->| ...
```


---

## Summary

| Property              | How Yz achieves it                                                    |
| --------------------- | --------------------------------------------------------------------- |
| Shared state safety   | Every value is protected — exclusive access guaranteed                |
| Concurrency           | Invocations with non-overlapping values run in parallel automatically |
| Ordering              | Invocations sharing a value run in spawn order                        |
| Deadlock              | Impossible — all values acquired atomically                           |
| Data races            | Impossible — exclusive access by construction                         |
| Async                 | Every invocation is async — suspension transparent at value use       |
| Structured lifetimes  | A boc waits for all descendant invocations before completing          |
| Return value escaping | Impossible — return values are bounded by their scope                 |
| Cancellation          | Via `cancel()` method on invocation handle                            |
| Performance           | Uncontended values are inlined/elided by the compiler                 |

---

## Theoretical Background

The concurrency model in Yz is a variation of the Behaviour Oriented Concurrency model developed at Imperial College London and Microsoft Research. In that model, protected
resources are called **cowns** (concurrent owners) and asynchronous units of work are
called **behaviours**. In Yz, a cown is any value and a behaviour is any boc
invocation — the concepts map directly onto the language's constructs and do not require separate primitives.

The formal model, semantics, and implementation details are described in:

> Cheeseman et al. (2023). *When Concurrency Matters: Behaviour-Oriented Concurrency*.[^boc-paper]
> Proc. ACM Program. Lang. 7, OOPSLA2, Article 276.

### Divergence from the Original BOC Model

The original BOC model is designed for languages with a **synchronous underlying
runtime**. A running behaviour acquires its cowns and then operates on them directly —
`account.balance -= amount` is a plain field write. Because inner operations are
synchronous, newly spawned behaviours can safely be appended to the **tail** of the
pending queue without breaking ordering guarantees.

Yz is different: **every invocation is async**. There is no synchronous field mutation
— `account.balance-=(amount)` is itself a boc invocation that must be scheduled. If
newly spawned invocations went to the tail of the queue, an unrelated external caller
could jump ahead of them, breaking the atomicity that the original model achieves for
free.

To preserve atomicity, Yz schedules non-recursive inner calls **next in line**: a newly
spawned invocation is inserted right after the currently running one, before any
externally-queued callers. Several inner calls made in a row keep the order they were written in.
This gives Yz the same atomicity guarantees as the synchronous BOC model, except across a value that
is not ready (see [Using a Value That Is Not Ready](#using-a-value-that-is-not-ready)).

The consequence is that **recursive calls** — such as `while` (whose body is implemented
as a recursive boc call) scheduling its next iteration — would also be placed next in
line, preventing any external caller from ever interleaving between iterations. Yz
resolves this with a different rule for recursion:

- **Non-recursive inner call** (calling a different boc) → scheduled next in line — atomicity preserved
- **Recursive inner call** (calling itself) → scheduled at the tail — external callers can interleave

This gives rise to a useful design principle: use `while` when you want to produce
values that external callers consume between iterations; use HOF methods like `each`
and `map` when you want sequential processing with no external interleaving.

See [While loop yield and external caller interleaving](/docs/Questions/solved/While%20loop%20yield%20and%20external%20caller%20interleaving.md) for the full analysis.

[^dining-philosophers]: [Dining philosophers problem](https://en.wikipedia.org/wiki/Dining_philosophers_problem)
[^boc-paper]: Cheeseman et al. (2023), [When Concurrency Matters: Behaviour-Oriented Concurrency](https://marioskogias.github.io/docs/boc.pdf)
