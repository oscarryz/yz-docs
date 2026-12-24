---
# OKF v0.3
type: example
generated: { by: "oscarryz", at: 2024-07-26T10:14:40-05:00 }
---
#example
[Dining Philosophers](https://en.wikipedia.org/wiki/Dining_philosophers_problem)

```js
// `uses` counts how many times the fork was used
Fork: {
  uses Int
}

Philosopher: {
  name String
  left Fork
  right Fork
  bites Int
  // Using the fields of `left` and `right` makes `eat` acquire both forks
  // at once, before it runs. It also needs `name` and `bites`, but those
  // are not shared.
  eat: {
    left.uses = left.uses + 1
    right.uses = right.uses + 1
    print("${name} is eating...")
    bites = bites + 1
  }
  // needs `bites`, so it runs after any `eat` already queued
  is_done: { bites >= 3 }
}

// Everyone eats once. Returns true if someone is still hungry
round #(table [Philosopher], Bool) {
  table.each({ p Philosopher; p.eat() })
  table.any({ p Philosopher; p.is_done() == false })
}

main: {
  // Setup
  //
  // Each philosopher's right fork is the next one's left
  f1: Fork(0)
  f2: Fork(0)
  f3: Fork(0)
  f4: Fork(0)
  f5: Fork(0)
  table: [
    Philosopher("a", f1, f2, 0),
    Philosopher("b", f2, f3, 0),
    Philosopher("c", f3, f4, 0),
    Philosopher("d", f4, f5, 0),
    Philosopher("e", f5, f1, 0)
  ]

  // Run
  //
  // The next round starts when `hungry` has a value, that is, when the
  // current round completes
  hungry: true
  while({ hungry }, { hungry = round(table) })
}
```

Forks shared by two philosophers put their `eat` calls in a queue. In each round:

```
a (f1, f2)   runs
b (f2, f3)   waits for a (f2)
c (f3, f4)   waits for b (f3)
d (f4, f5)   waits for c (f4)
e (f5, f1)   waits for a (f1) and d (f5)
```

It cannot deadlock, because no philosopher ever holds one fork while waiting for the other. Calling
`a` and `c` first, then `b` and `d`, then `e`, would let two eat at the same time.
