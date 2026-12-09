# Runner test fixtures

Use [internal/testkit](../internal/testkit) for waits in new Go tests.

- Use `testkit.Deadline` to limit an operation to its own budget or the test deadline, whichever comes first. Give that context to `Poll` and pass the probe context to any RPC or command. Polling stops on success, a fatal probe error or expiration. Return false and nil for an observation that should be retried.
- Create fixtures with `NewFixture` when a worker can outlive its caller. Put its files under `Dir`, register teardown with `Cleanup`, and call `OwnWorker` before starting each worker. It registers a prompt cancel callback and a bounded join. Before teardown, the fixture cancels all owned workers and then joins them, even if the test leaves early. Check errors from any explicit `Join`. A failed join keeps the fixture directory and skips registered teardown. Use a fresh cleanup deadline for joining work that was just canceled.
- On Linux, use `StartChild` for subprocesses. Its watchdog kills the group on deadline, leader exit or explicit stop. It checks procfs for live members before reaping the leader, so zombies don't hold cleanup open. `Join` reports watchdog expiry even if the leader exits successfully. Otherwise it reports the leader status and group cleanup errors. `Stop` bounds early cleanup and is also registered automatically. Keep descendants in their group. Use files or writers that return promptly for subprocess output.

The job runs on every pull request and checks added lines in all `*_test.go` files and in Go files under directories named `fixtures`, `testhelpers`, `testutil`, `testutils`, or `testkit`. The implementation files under `internal/testkit` are exempt so the kit can implement the primitives. Its tests are checked. Put new Go-only fixture helpers in one of those directories or in a `*_test.go` file. Move older helpers that live elsewhere when their tests migrate.

The check flags raw sleep and timer APIs, context deadline constructors, raw subprocess construction and Wait calls, empty selects, and receives outside a select's communication case. A select without a default must receive directly from a `Done()` method call in one of its cases. Use `testkit.Deadline` to create the context for that case. This syntax check cannot distinguish a channel in a `for range` loop from other ranged values without type checking. View the same check locally with `go run ./internal/cmd/testrawwait <base> <head>`. Git-detected renames compare the old and new file, so moving a file preserves its existing waits while added waits still fail. Existing tests can migrate independently.

## Short v3block qualification

Use `bash scripts/test-v3block-short.sh` on the qualification host. It runs the
uncached short pack with a 25-minute Go test timeout. The December 9 Linux merge
qualification for PR #338 timed out at 600 seconds in short mode and completed
the full package in 637 seconds. The completed full run supplies the timing
baseline while the short run has no completion time. The launch test requires
at least twice that measurement, and 25 minutes provides 1,500 seconds.
Update the timing baseline and revisit the timeout when a newer measurement
is available. [Runner PR #338](https://github.com/pingqiu/sw-test-runner/pull/338)
