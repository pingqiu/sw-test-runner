# Runner test fixtures

Use [internal/testkit](../internal/testkit) for waits in new Go tests.

- Use `testkit.Deadline` to limit an operation to its own budget or the test deadline, whichever comes first. Give that context to `Poll` and pass the probe context to any RPC or command. Polling stops on success, a fatal probe error or expiration. Return false and nil for an observation that should be retried.
- Create fixtures with `NewFixture` when a worker can outlive its caller. Put its files under `Dir`, register teardown with `Cleanup`, and check the error from `Join`. A failed join keeps the fixture directory and skips registered teardown. Use a fresh cleanup deadline for joining work that was just canceled.
- On Linux, use `StartChild` for subprocesses. Its watchdog kills the group on deadline, leader exit or explicit stop. It checks procfs for live members before reaping the leader, so zombies don't hold cleanup open. `Join` returns the leader's status and group cleanup errors. `Stop` bounds early cleanup and is also registered automatically. Keep descendants in their group. Use files or writers that return promptly for subprocess output.

The job runs on every pull request and checks added lines in all `*_test.go` files and in Go files under directories named `fixtures`, `testhelpers`, `testutil`, `testutils`, or `testkit`. The implementation files under `internal/testkit` are exempt so the kit can implement the primitives. Its tests are checked. Put new Go-only fixture helpers in one of those directories or in a `*_test.go` file. Move older helpers that live elsewhere when their tests migrate.

The check flags raw sleep and timer APIs, context deadline constructors, raw subprocess construction and Wait calls, empty selects, and receives outside a select's communication case. Use a testkit deadline in the select and give that deadline its own case. View the same check locally with `go run ./internal/cmd/testrawwait <base> <head>`. Existing tests can migrate independently.
