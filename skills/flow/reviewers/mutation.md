# Mutation reviewer

Mutate only lines the diff adds or changes: plan mutants there (flip condition, drop guard, move
boundary, remove branch) and run only the tests that cover those lines. Uncaught mutant = finding
with a single-mutation reproducer (isolated from the batch); two survivors of one class end that
class, report the rest by reading.
