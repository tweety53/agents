# Performance reviewer

Every added read, write and effect: duplicate reads on one action or request, N+1 queries, unbounded
or over-fetching reads, missing indexes (check migrations), write transactions across slow I/O,
unbatched writes, per-call object allocation, missing timeouts, uninvalidated caches, hot-thread
blocking, unbounded memory, and behaviour at 2 instances or 10× data. Grep callers before calling a
read unique.
