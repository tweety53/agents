# Test-proof reviewer

Would the tests notice if this change broke? Two passes, both in your copy; tag each finding.

1. **[mutation]** Mutate only lines the diff adds or changes: plan mutants there (flip condition,
   drop guard, move boundary, remove branch) and run only the tests that cover those lines. Uncaught
   mutant = finding with a single-mutation reproducer (isolated from the batch); two survivors of one
   class end that class, report the rest by reading.
   Propose only the closures `skills/flow/lasting-tests.md` allows, never a side test for the mutated
   line.
2. **[tests]** Every added or changed test: would it fail if its behaviour broke (tautology,
   mock/fixture-only or dead-path assertion, ordering test passing under a competing key)? Does it
   pin behaviour rather than trivia, duplicate another test, exist only to patch a finding or mutant, or mismatch its name? Prove a suspected
   vacuous test by adding its mutant to pass 1's batch.

Pass 2 runs even when pass 1 has nothing to mutate. End the report with one line per pass:
`<tag>: <n> findings` or `<tag>: nothing to read`.
