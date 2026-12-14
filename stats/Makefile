.PHONY: test web-test web-build web-dist policy-copy build up down restart

# Runs the Go test suite. Tests that need the compose stack's PostgreSQL
# skip themselves with a clear message when it is not running.
#
# internal/web and cmd/flowd both embed web/'s build output
# (internal/web/dist, via //go:embed) and therefore do not compile at all
# without web-build having run first -- deliberately: task 12's own
# requirement is that a build with no dist/ present fails loudly at
# compile time, never silently at runtime. web-build is a prerequisite
# here so a plain `make test` on a fresh checkout builds the SPA it needs
# rather than hitting that failure; running `go test ./...` directly,
# skipping this Makefile, still hits it exactly as intended.
test: web-build policy-copy
	go test ./... -race -count=1

# Runs the SPA's own test suite (vitest).
web-test:
	cd web && { test ! -L node_modules || { echo "refusing npm ci over a symlinked web/node_modules -- it empties the shared directory (kan-1037)" >&2; exit 1; }; } && npm ci && npm test

# Builds the SPA with Vite, into internal/web/dist -- see
# web/vite.config.ts's own comment for why that directory, not web/dist,
# is the build's outDir.
web-build:
	cd web && { test ! -L node_modules || { echo "refusing npm ci over a symlinked web/node_modules -- it empties the shared directory (kan-1037)" >&2; exit 1; }; } && npm ci && npm run build

# Builds the SPA only when internal/web/dist holds no index.html. The
# .flow/project.md `## test` and `## lint` lines that compile internal/web
# or need web/node_modules run it first, so a worktree builds the SPA the
# first time one of them runs and a change that runs none never does
# (KAN-987).
web-dist: internal/web/dist/index.html policy-copy

# Copies the Allowed pairs table beside internal/modelpolicy/embedded/embed.go,
# which //go:embeds it into flowd (KAN-1067) -- fresh on every web-dist, build
# and test line, so flowd serves the table of the checkout it was built from.
# The copy is gitignored, like internal/web/dist. It lands through a temp file
# and a rename because the `## test` list's lines run concurrently (see the
# lock below): a plain cp truncates the file a sibling's compile may be
# embedding at that moment.
policy-copy:
	@dst=internal/modelpolicy/embedded/model-policy.md; \
	cp ../skills/flow-contracts/model-policy.md "$$dst.tmp.$$$$" && mv -f "$$dst.tmp.$$$$" "$$dst"

# The `## test` list's commands run concurrently (flow-guard run-verify-list),
# and each opens with `make -s web-dist`, so the build takes a lock in the
# git dir -- outside the tree, where the suites watch for changes -- and a
# second caller waits for the first build instead of running `npm ci` over it.
# A build killed by a signal (SIGKILL anywhere; SIGTERM/SIGINT where /bin/sh is
# dash, whose EXIT trap does not run on a signal) leaves the lock, so a caller
# that cannot take it within 600s fails naming the directory to remove.
internal/web/dist/index.html:
	@lock="$$(git rev-parse --path-format=absolute --git-path web-build.lock 2>/dev/null)" || lock="$${TMPDIR:-/tmp}/flow-web-build.lock"; \
	n=0; until mkdir "$$lock" 2>/dev/null; do \
		n=$$((n+1)); [ $$n -lt 600 ] || { echo "web-dist: lock $$lock not taken within 600s -- remove it if no build is running" >&2; exit 1; }; \
		sleep 1; \
	done; \
	trap 'rmdir "$$lock"' EXIT; \
	[ -f $@ ] || $(MAKE) web-build

# Both binaries: the Vite build, then `go build`, in that order -- never
# the other way around -- so the embedded assets `go build` bakes in are
# always the ones just produced, never a stale dist/ left over from an
# earlier build.
#
# `go build ./...` stays, and stays FIRST. It is what holds every library
# without a binary of its own compiling under this target;
# the two `-o` lines below name two packages and would silently stop
# compiling the rest. Running it first also means a compile error anywhere
# in the module fails before either bin/ artifact is rewritten, so a failed
# build leaves the previous binaries intact rather than half-replaced.
#
# The two `-o` lines are what make bin/flowd and bin/flow real files:
# `go build ./...` compiles every package and then DISCARDS the resulting
# binaries, which is why the documented launch sequence used to carry a
# second, hand-written `go build -o bin/flowd ./cmd/flowd` after this
# target -- and why an operator who skipped that half ran whatever stale
# bin/flowd was already on disk. stats/internal/repotest/make_build_test.go asserts all
# three lines are present, over `make -n build`.
#
# bin/flow-guard is the Go ports of the guard scripts (cmd/flow-guard),
# built here so `make build` compiles every binary; stats/internal/repotest/make_build_test.go
# asserts its line too. Nothing runs this copy: `setup.sh global` builds
# the `flow-guard` on PATH into ~/.local/bin.
build: web-build policy-copy
	go build ./...
	go build -o bin/flowd ./cmd/flowd
	go build -o bin/flow  ./cmd/flow
	go build -o bin/flow-guard ./cmd/flow-guard

# Brings up the dedicated flow-postgres container (see docker-compose.yml).
# Does not touch any other compose stack running on this machine.
up:
	docker compose up -d

down:
	docker compose down

# Rebuilds and restarts the LIVE stack: the flow-postgres container and the
# flowd daemon on its default port. `up`/`down` above manage the container
# alone; this is the whole-stack equivalent, for when the daemon is running
# stale code.
#
# `build` is a PREREQUISITE, not a recipe step, and the ordering is the point:
# Make runs it to completion before the recipe's first line, so a broken SPA
# build or a Go compile error fails with the running daemon still up and
# serving. Stopping first and building second would turn every failed build
# into unplanned downtime.
#
# THAT PREREQUISITE IS ALSO WHAT PRODUCES $(LIVE_BIN), and is now the only
# thing that does. This recipe used to carry its own
# `go build -o $(LIVE_BIN) ./cmd/flowd` after the container steps, from when
# `build` ran a bare `go build ./...` and therefore compiled the daemon and
# threw the binary away (KAN-170). `build` names both outputs now, so that
# line rebuilt a file the prerequisite had already written moments earlier.
# Removing it makes the dependency load-bearing rather than decorative: drop
# `build` from the line below and this target starts whatever stale
# $(LIVE_BIN) is on disk, with nothing left to refresh it. That is what
# stats/internal/repotest/make_build_test.go's `restart depends on build` case pins.
#
# THIS KILL IS PORT-DRIVEN, deliberately -- and it stays port-driven now that
# a pidfile exists. flowd writes a pidfile on EVERY start, however it was
# started: internal/pidfile claims $TMPDIR/flowd-<port>.pid before the store
# is opened, so the hand-started `./bin/flowd` this target usually finds has
# one too. The old reason for not reading a pidfile here -- that a pidfile
# *this target* wrote would be absent exactly when it is needed -- is
# therefore gone.
#
# The reason that remains is the other one, and the daemon writing its own
# file does not overturn it: a `kill` driven by a file whose path a caller can
# name is the hazard; a `kill` driven by "who holds this port" has no such
# handle. $(LIVE_PORT) is `override` so it cannot be repointed at
# another service's port from the command line.
#
# The port also remains the better answer to "which process IS the live
# daemon": whatever holds $(LIVE_PORT) is by definition the thing a restart
# has to replace -- including a daemon whose pidfile someone removed by hand,
# and excluding one whose pidfile is stale because it was SIGKILLed.
#
# The daemon is started by `flow setup start-daemon`: through the launchd agent
# when the operator has loaded it, so it keeps the agent's environment
# (FLOWD_JIRA_*), else detached in its own session -- the operator's own
# foreground run dies with their terminal, and this target is invoked from
# wherever, so a child of `make` would die when Make exits. A detached start
# writes to $(LIVE_LOG) rather than the terminal for the same reason.
#
# A DETACHED LIVE DAEMON HARVESTS TRANSCRIPTS UNATTENDED. It scans the real
# FLOW_TRANSCRIPTS_DIR every 5s (harvestInterval, cmd/flowd/main.go) and
# writes into the live database -- during this repo's own development an agent
# left running that way harvested 2,961 transcript offsets before anyone
# noticed (see .flow/project.md's `## run` section). That is the intended
# behaviour of the live stack, not a defect, but it is why this target restarts
# the live daemon rather than silently starting one that was never running:
# see the "was not running" branch below, which says so instead of assuming
# the operator wanted a daemon.
override LIVE_PORT := 4173
override LIVE_BIN := bin/flowd
override LIVE_LOG := /tmp/flow-live.log

# `restart` touches $(LIVE_MARKER) before it kills the live daemon and removes
# it on every exit after that: once the new daemon answers, or when the old
# one will not exit or the new one never answers. Its reader is `do`
# (stats/internal/client/client.go), which re-dials a refused connection while
# the marker is fresh, so a `flow` call made during the swap waits for the new
# daemon instead of falling back. The compose and CLI-install steps run before
# the kill so the gap the marker covers is the daemon swap alone.
override LIVE_MARKER = $${TMPDIR:-/tmp}/flowd-$(LIVE_PORT).restarting

# Where `restart` installs the `flow` CLI. Hardcoded rather than
# configurable: this is the one path already on the operator's PATH, and a
# variable here would let a caller install the CLI somewhere that is not the
# one every /flow* command actually invokes -- which is the failure this
# install exists to prevent, not a flexibility worth having.
override LIVE_CLI := $(HOME)/.local/bin/flow

restart: build
	# `up -d` alone: it creates or starts the store's container when it is
	# absent or stopped and leaves a running one untouched. `restart` is
	# rebuilding flowd and the CLI, never the store -- a `docker compose
	# restart` here bounced flow-postgres on every landing, killing every
	# live run's in-flight writes and every concurrent store test run
	# (57P01) mid-session, which CLAUDE.md's "Never stop the dev workspace's
	# stats service or its storage" forbids.
	docker compose up -d
	# The CLI is installed here, unlike the daemon, because half of this
	# repository's behaviour lives in `cmd/flow` rather than in `flowd`
	# -- `state set`'s own validation and the instant it stamps are the
	# CLI's, and no daemon restart makes a new one of those live. Installing
	# only the daemon left the two halves of KAN-284 split across two
	# binaries: the store refused a malformed merge base while the stale CLI
	# still failed to stamp `updatedAt`, so the defect that change fixed was
	# still live on a stack that had just been "restarted".
	#
	# `build` cannot cover this one the way it covers $(LIVE_BIN): it writes
	# `bin/flow`, which is not on the operator's PATH, and $(LIVE_CLI) is.
	@mkdir -p $(dir $(LIVE_CLI))
	go build -o $(LIVE_CLI) ./cmd/flow
	@echo "restart: installed the flow CLI to $(LIVE_CLI)"
	@touch "$(LIVE_MARKER)"; \
	trap 'rm -f "$(LIVE_MARKER)"; exit 130' INT TERM; \
	pid="$$(lsof -ti tcp:$(LIVE_PORT) -sTCP:LISTEN 2>/dev/null | head -1)"; \
	if [ -n "$$pid" ]; then \
		echo "restart: stopping flowd $$pid on :$(LIVE_PORT)"; \
		kill "$$pid" 2>/dev/null; \
		for i in $$(seq 1 300); do \
			kill -0 "$$pid" 2>/dev/null || break; \
			sleep 0.1; \
		done; \
		if kill -0 "$$pid" 2>/dev/null; then \
			echo "restart: flowd $$pid did not exit within 30s -- still holding :$(LIVE_PORT)" >&2; \
			rm -f "$(LIVE_MARKER)"; \
			exit 1; \
		fi; \
	else \
		echo "restart: nothing was listening on :$(LIVE_PORT) -- starting a daemon that was not previously running"; \
	fi
	# Started through the launchd agent when it is loaded, so flowd keeps the agent's
	# EnvironmentVariables (FLOWD_JIRA_*); a hand start inherits this shell's environment
	# and comes up without Jira (cmd/flow/setup_daemon.go).
	@$(LIVE_CLI) setup start-daemon ./$(LIVE_BIN) $(LIVE_LOG)
	@echo "restart: waiting for flowd to answer on :$(LIVE_PORT)"
	@trap 'rm -f "$(LIVE_MARKER)"; exit 130' INT TERM; \
	for i in $$(seq 1 60); do \
		curl -sf http://127.0.0.1:$(LIVE_PORT)/api/v1/changes >/dev/null 2>&1 && \
			{ echo "restart: ready on http://127.0.0.1:$(LIVE_PORT)"; rm -f "$(LIVE_MARKER)"; exit 0; }; \
		sleep 1; \
	done; \
	echo "restart: flowd did not answer on :$(LIVE_PORT) within 60s -- see the log named above" >&2; \
	rm -f "$(LIVE_MARKER)"; \
	exit 1
	# The `flow-guard` on PATH is a build of this checkout too
	# (installGuardBinary, cmd/flow/setup.go), so it is rebuilt here by the
	# same builder `setup.sh global` uses -- a file in its place that is not
	# a flow-guard build is skipped, never overwritten, and exits 1.
	# Last, after flowd is back: a failure here never leaves the CLI and
	# daemon split.
	FLOW_SETUP_REPO_ROOT=$(abspath ..) $(LIVE_CLI) setup guard-binary
