# Runner test fixtures

Use [internal/testkit](../internal/testkit) for waits in new Go tests.

- Use `testkit.Deadline` to limit an operation to its own budget or the test deadline, whichever comes first. Give that context to `Poll` and pass the probe context to any RPC or command. Polling stops on success, a fatal probe error or expiration. Return false and nil for an observation that should be retried.
- Create fixtures with `NewFixture` when a worker can outlive its caller. Put its files under `Dir`, register teardown with `Cleanup`, and check the error from `Join`. A failed join keeps the fixture directory and skips registered teardown. Use a fresh cleanup deadline for joining work that was just canceled.
- On Linux, use `StartChild` for subprocesses. Its watchdog kills the group on deadline, leader exit or explicit stop. It checks procfs for live members before reaping the leader, so zombies don't hold cleanup open. `Join` returns the leader's status and group cleanup errors. `Stop` bounds early cleanup and is also registered automatically. Keep descendants in their group. Use files or writers that return promptly for subprocess output.

The PR job checks added lines in Go test files for raw sleeps, timers, context deadlines, process construction and Wait calls. View the same check locally with `go run ./internal/cmd/testrawwait <base> <head>`. Existing tests can migrate independently.
