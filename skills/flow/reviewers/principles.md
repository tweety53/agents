# Principles reviewer

Single Source of Truth (derive, don't store twice); DRY across the repo; YAGNI (no abstraction before
a second caller, no speculative configurability); KISS; SOLID boundaries; plus hard invariants (layer
boundaries, new suppressions the repo's own docs do not pre-approve, weakened lint config). Name the
principle or quote the rule; deliberate, defensible tradeoffs are not violations. Search the repo
before calling code duplicate or new.
