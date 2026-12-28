---
name: write-tests
description: Use for every change to source code, before writing the change - how to write a test that would catch the bug, what to cover, and what the tests check will refuse.
---

# Tests that would catch it

## Do this

1. Find the tests next to the code and the command that runs one file. Use the same framework, helpers and style.
2. Write the test first. Run it and **see it fail for the reason you expect**. A test that was never red proves nothing.
3. Make the change. See it pass.
4. Run the tests of the package you changed, then what CI runs in full (on a build host: skill `build-hosts`).

For a bug: first a test that reproduces it, with the input from the report.

## What to cover

- what the change is for, from the outside: call it as its user does
- the edges: empty, one, many, the largest allowed, missing, twice at the same time
- what must be refused: wrong input, a user without the right, somebody else's record
- what must stay as it was, when you change shared code

## Rules

- Test behaviour, not wiring. A test that only checks that a mock was called with what you just passed is no test.
- Mock only what you cannot run: the network, the clock, a paid service. Use the real database when the repo's tests do. An SQL statement is not tested by a mock.
- No sleeps. Wait for the condition, or control the clock.
- Each test makes its own data and does not depend on the order.
- Never make a test green by loosening its assertion, raising a timeout, updating a snapshot you did not read, or deleting it. If a test is wrong, say why in the commit.
- A test that already failed before your change: show it (`git stash` is shared between worktrees, so use a second worktree of the base), leave it, and report it.
- Names say what holds: `refuses an expired token`, not `test 3`.

## How it is checked

fleetd reads the real diff, and `fleet-check tests` does the same in CI:

- source changed and no test changed: red. When there truly is nothing to test, give the reason as a trailer of a commit: `No-Tests: only a log line moved`. Two words at least. The reviewer reads it.
- a new `.skip` or `.only`, `xit`, `fit`, `xdescribe`, `@pytest.mark.skip`, `@unittest.skip`: red, and no reason helps.
- a new skip that can depend on the machine (Go's `t.Skip`, `pytest.mark.skipif`, `skipTest`): red without a `No-Tests:` trailer that says why.

It cannot see whether a test is any good. The reviewer does, by asking: which line of the change could I break without a test turning red?
