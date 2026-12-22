# wordcount: the fleet's sample project

A tiny Go module (a word-count library and `cmd/wc`) with a plan for the
fleet to build out, end to end: import, dispatch, block, review, check, merge.

    wordcount/        the library and its tests
    cmd/wc/           the CLI
    plan.yaml         2 milestones, 4 tasks, checks and risky paths
    specs/            the specs the tasks build against
    views/            2 custom views for the project's TUI tab
    skills/go-cli/    a skill for the project's library (wc-flags asks for it)

To run it, make this directory a repository of its own under the code
directory, with `main` as its base, then on fleetd's machine:

    fleetctl skills lib wordcount add skills/go-cli
    mkdir -p "$STATE_DIR/views/wordcount" && cp views/*.yaml "$STATE_DIR/views/wordcount/"
    fleetctl project add wordcount --repo wordcount --plan plan.yaml
    fleetctl project show wordcount

`$STATE_DIR` is fleet.yaml's `state_dir` (views go in `views.dir`, default
`state_dir/views`; or set `views.repo_dir: views` and fleetd lists
the repo's own `views/` too). `count-chars` and `stopwords` are ready at once;
`wc-flags` waits for `count-chars` to merge, `wc-json` for both.
