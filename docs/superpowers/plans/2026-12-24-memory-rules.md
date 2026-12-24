# Memory rules: plan

Spec: section 5 "What a memory is", 11.3, 11.4. Switch: `KARMAX_MEMORY_FACTS`; unset changes nothing.
`1` is the rules with today's audience (this chat only). `told` is also the wider audience: every reader was told it, or
it was said where all staff may read. The operator confirms `told` before it is used.

|#|Files|Names others call|Tests|
|---|---|---|---|
|1. The rules, as one pure function|`internal/memory/answers.go`|none|a table with one scenario a rule; each rule left out fails|
|2. Keeping them|`internal/store/migrations_facts.go`, `memory_facts_store.go`, `internal/memory/facts.go`, `outbox.go`|`Manager.Learn(ctx, []Said)`, `Manager.Unsay(ctx, Source)`, `ManagerFactory.UseFacts(FactsConfig)`, `Directory`, `Claim`, `Said`|crash before and after the commit, both rows in the outbox, a message edited, deleted, read twice|
|3. Who may see one|`internal/memory/readers.go`, `recall.go`, `source.go`|`Source.Told`, `OpenTo`, `Direct`|namesakes, unverified handle, members that change, two companies' rooms, a leaver; both audiences|
|4. Showing|`internal/memory/show.go`, `recall.go`; the callers' cuts|`SearchResult.Cut(n)`|within n, current first, around the match|
|5. The chat reader|`internal/chatmemory/facts.go`|`Config.Facts`, optional `Roster` on a `Source`|recorded replies|
|6. The company|`internal/memory/company90/`|none|90 days, two seeds, clean and bad delivery, both audiences, rules left out|

## How it works

- **What was said is kept, and what is so is worked out from it.** `memory_tellings` has a row for each claim of each
  message: question, value, kind, who, when, and who was told. The values of a question are a pure function of its
  tellings in the order they were said. A late message, a message read twice, an edit and a deletion need no code of
  their own: the function runs again.
- **One value is one document.** Its text changes only when its state does ("Earlier, until ..."), so a fact said again
  costs no write to GitLoom. Documents, tellings and outbox rows change in one database transaction.
- **The question** is found by its name, else the decider (`Reconciler`, which exists) is asked whether the new fact and
  a held one answer the same question. Only that is judged. What ends, what is a dispute and who may see it is code.
- **The answer shown** is made from the tellings the readers may see: their own words, their own room, their own dates.
- **Old memories** keep their documents, sources and rules.
