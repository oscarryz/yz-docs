2026-12-24:

- **Update**: [8. Concurrency](./08-concurrency.md): a call never pauses the body, cowns are released when the body ends, closure arguments count toward the cowns a call needs, and a call that needs a value that is not ready steps aside. The compiler does not implement this yet (YZC-0124).
- **Update**: [10. Standard Library](./10-standard-library.md): `while` waits for its condition's value, not for its body to complete.

2026-10-06:

- **Update**: [1.13 Non-Word Method Evaluation Order](./01-lexical-structure.md), [Expressions](./03-expressions-and-statements.md) and [Grammar](./02-grammar.ebnf.md): stated that non-word invocation chains are left-associative (`a ++ b ++ c` is `(a ++ b) ++ c`).

2026-09-24: 

- **Creation**: [index.md](./index.md) added to the folder
