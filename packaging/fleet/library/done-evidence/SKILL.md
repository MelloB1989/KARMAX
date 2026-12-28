---
name: done-evidence
description: Use before you report any task as finished - what counts as proof, the report's exact form, and why fleetd sends a report back.
---

# Done means shown

"It should work" is not done. A claim without a command, its result and the commit it ran on is a guess.

## Before you report

1. Read the brief again, line by line. For each thing it asks, name the proof: a test, a job, a screenshot, a line of the diff.
2. Read your whole diff: `git diff origin/<base>...HEAD`. Take out what the task did not ask for.
3. Commit everything. `git status --porcelain` prints nothing.
4. Run the full tests **on that commit**, as a job (skill `build-hosts`). When a screen changed, the browser tests too (skill `browser-tests`).
5. Push. The commit you report is the branch's last one.

If you commit again after the run, run it again.

## The report

    branch: fleet/<you>/<topic> @ <short sha>, pushed
    did: <path> — <what, 10 words at most>
    tests: `<exact command>` → <result line>, <job id>
    proof: <job id, artifact or link>
    undone: <list> | none
    seen, not touched: <list> | none
    needs: <change in a file you don't own> | none
    done

The `proof:` line may be left out when the tests line names the job.

## Be exact

- Quote the result line as it was printed. Do not round, and do not write "all tests pass" when you ran some of them.
- Say what you did **not** run or could not check, and why. `unverified:` before anything you only believe. An honest gap is worth more than a claim that falls over later.
- A failure you saw goes into the report, also when it went away.
- "Not used anywhere" needs the search that shows it.
- Something asked for and not done goes under `undone:`, never left out.
- No secrets, no personal data, no customers' names, in the text or in the pictures.

If you cannot finish, start the report with `blocked.` and say what is missing. That report goes through. Do not report half as done.

## How it is checked

By the rules of the task, fleetd reads the report and compares it with the branch. Your `fleetctl tell` fails, with the reasons, when

- there is no commit, no tests line, or no proof
- the branch is not at the commit you name
- a job you name does not exist, is not your task's, did not end 0, ran on another commit, or on other files than the commit's
- the change itself lacks something: no test for changed source, a new `.skip` or `.only`, no browser result

The report was then **not delivered**: put it right and send it again. The same checks run once more when the change is merged.
