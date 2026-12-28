---
name: browser-tests
description: Use when a change can be seen or clicked - pages, components, styles, forms, navigation - to prove it in a real browser with Playwright and leave the result file the check asks for.
---

# Prove it in a real browser

A component test does not show that the page works. Open the page, do what the user does, look at it.

## Write the test

- Start where the user starts, signed in as the right role. Test a second role that must not see it.
- Find things as a user does: `getByRole('button', { name: 'Save' })`, `getByLabel('Email')`, `getByText(...)`. A test id only when there is no other way. No CSS paths, no XPath.
- Click and type for real. Do not call the app's functions from the test, and do not use `force: true`.
- Wait by asserting: `await expect(page.getByText('Saved')).toBeVisible()`. Never `waitForTimeout`.
- Assert what the user sees at the end, **and that it is still there after a reload**.
- Fail on what the user does not see: listen to `pageerror`, `console` errors and responses of 400 and above, and assert there were none you did not expect.
- Cover the empty state, the error state and a long text, not only the good path.
- Look at the narrow screen too when the page is used on phones: `page.setViewportSize({ width: 390, height: 844 })`.

## Run it

On a build host (skill `build-hosts`), with your work committed:

    fleetctl job run --kind test --cpu 4 --mem 8 --timeout 20m \
      --artifact browser-results.json --artifact 'test-results/**' -- \
      'PLAYWRIGHT_JSON_OUTPUT_NAME=browser-results.json npx playwright test --reporter=json'

Name single spec files after `test` while you work. The run your report names is the whole suite, or the command your brief says counts.

Set in the Playwright config, if the repo does not already: `trace: 'retain-on-failure'`, `screenshot: 'only-on-failure'`. Use the repo's own config, base URL and sign-in helper. Never put a password in a test or a command.

Take a screenshot of the finished state, and **look at it yourself** before you report: cut-off text, overlap, wrong language, a spinner that never ends.

## When it fails

- Open the trace. Do not add a retry or a longer timeout before you know why.
- A test that passes only sometimes is a failure: in the test or in the product. Find which.
- The app does not start: that is the finding. Report it with the log's decisive line.

## How it is checked

When the diff touches a path that a rule calls a screen, there must be a job of your task that

- ran on your final commit, on exactly its files, and ended 0, and
- left `browser-results.json`, Playwright's own json report: at least one test passed, none failed, no error outside the tests.

A new commit needs a new run. Skipped and flaky tests do not count as passed.
