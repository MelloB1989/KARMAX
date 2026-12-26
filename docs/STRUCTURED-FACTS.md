# Structured facts on KARMAX's side (design; phases 1 to 4 are built, section 6)

Base 9c6e63c3; GitLoom: docs/design/structured-facts.md (gl-next); on agent-05's people folders (people-dirs @ 3c8f5877).
Switch name: KARMAX_MEMORY_FACTS is taken (facts.go:51, off|here|told|mark), so this is **KARMAX_MEMORY_FACTCHECK=off|shadow|fields|on**:
fields is shadow plus the prompts and parameters of phase 4; on is fields plus the decision of phase 5 (until then, fields).

## 1. What each way of saving gives
Record = GitLoom's line: subject (person|project|company|topic:slug), kind (profile, trait, preference, fact, rule, decision,
event, state: record.go:33 = agent-05's peopledirs.go:62), field (optional), valid, said, src, aud, boundary, replaces.
- Rule-derived on every path: said = Source.At; src = Channel:Conversation or MessageID (source.go:36-66); aud = audienceTag
  without its prefix (operator|boundary|chat-<hash16>, provenance.go:222); boundary = Source.Boundary; valid end = ExpiresAt.
- Chat extraction, old track (extract.go:36): the call already asks fact/subject/category/when and, on agent-05's branch, kind.
  Add to the same JSON: `subject_type` (person|project|company|topic) and `field` (one of a list sent in the prompt, else "").
- Chat facts track, KARMAX_MEMORY_FACTS (facts.go:78): about->subject, matter->field, value->value, all asked already. kind by
  rule: stated/changed/corrected->fact, or state when matter is "status"; ended->a valid end on the held record; plan->decision
  marked not decided; nickname->an alias row; joke->nothing. This track keeps its own question store and compare (facts.go:870);
  only its documents (facts.go:1041) gain the record line. It is not checked twice.
- memory.ingest (memory_ingest.go:53-65), and calls, which use it (voicehost.go:1218): three optional params subject, kind,
  field. Without them, by rule: person:<slug> tag (source.go:309) -> person; category -> kind (preference->preference,
  feedback/rule->rule, people/relationship->profile, decision->decision, a dated one->event, else fact); no field.
- Mail and other source events (reflexhost.go:202-216): no model call there; subject from src.Subject() by register lookup only,
  kind event when dated else fact, no field. They mostly come back undecided/new, as today.
- Claude sessions: capture (capturemodel.go:129) adds subject_type/kind/field to its JSON; automemory (automemory.go:332) by rule. Loops (LoopLog, loophost.go:771) are logs: untouched.
- One slug per subject: people through agent-05's register (Named, never a guess, two -> none, first name alone -> no folder).
  Companies and projects: the same tables with a type column (subject_slugs/subject_aliases/subject_unresolved), to be agreed
  with agent-05 rather than doubled. Companies are seeded from people.Companies and the organisation profiles. A boundary may
  be the operator's private life, so it is a company only when one of those has its name too; the rest are counted in the
  seeding log line and not seeded. Projects from repo refs
  (Source.Refs "pr:owner/repo#n", source.go:61) and the repositories named in full in the configuration, or by
  `karmax memory subjects add`. Nothing else creates a slug: a subject given to ingest is looked up, and counted when unknown.
- The operator is one fixed subject, person:operator, never a slug of their name; nobody else is given that slug. Their
  names and logins in the configuration, and the names and handles of their row in the directory of people, resolve to it.
  A name they share with somebody else names neither.
- Groups (decided): GitLoom has no type for them, so a group in the register goes as topic:group-<slug>.
- A slug is a-z, 0-9 and hyphens. A name with other letters keeps what it has of those and gets a short hash of the whole
  name (store.PlainSlug), always the same one. Names compare by store.AliasKey, which keeps the vowel signs of Indic
  scripts; keys stored before it did are made again from the names as given when a process first uses the tables.
- None known: subject topic:<slug of the subject words>, the name counted in subject_unresolved, as person_unresolved does now.

## 2. Order at a save (on)
In saveJudged (deciding.go:105) before reconciled (reconcile.go:132):
1. POST /v1/facts/check with the record and source_as_good (by rule: the new source is the operator, or the same channel
   class as the held one's src).
2. same -> nothing written; the end rule of again (reconcile.go:229) still applies; "said again" is a count until GitLoom's
   POST /v1/facts takes a same verdict that appends src (needs GitLoom).
3. update -> written with replaces=of, only if sameReach (reconcile.go:655) holds for `of`'s KARMAX sources; the old record is
   kept as history by GitLoom (past/), never overwritten: replacing in place answered 62-71% against 81% (reconcile.go:62-66).
4. undecided/contradicts -> the decision model (factJudge -> Jev, memoryhost.go:286) judges the up-to-8 candidates, as today.
   Candidates = check's plus queuedNear (reconcile.go:534): rows in the outbox that GitLoom has not seen yet.
5. new -> written.
- Leaks: GitLoom filters candidates by aud+boundary equality; KARMAX filters again by sameReach, because "operator audience may
  be replaced only by the operator" (reconcile.go:660) has no tag. A candidate that fails is never shown to the model.
- Outbox: check when the row is judged (queue time); the row keeps verdict, of and seen_version. At send, POST /v1/facts with
  seen_version; 409 is a new class in outboxbatch.go (not refusedForGood, outbox.go:1545): the row goes back to be checked and
  judged again with the 409's current state, at most twice, then written as undecided (GitLoom tags it `unchecked`).
- Two chats, same second: same process -> the second sees the first's row through queuedNear -> same. Two writers -> both
  "new", the second gets 409, re-judges -> same, dropped.
- GitLoom down or slow (check timeout 2 s) or older (404 on /v1/facts/check, remembered 10 min, as ensureNamespace does at
  gitloom.go:137): today's path exactly (near + reconciled + /v1/memories). Check present but no POST /v1/facts: the record
  line goes in the /v1/memories content (agent-05's provenance.go keeps it) and the outbox reads back as today.
- Place: check's place is used instead of PathFor when on; for people it equals PersonPath except decision (GitLoom:
  decisions.md, agent-05: facts.md) -> one of them changes; I propose agent-05 follows GitLoom.

## 3. Reading
- In recall (recall.go:179, before find/askStore): names in the question resolved against the registers (alias, exact token,
  longest first), field words against the field list; with no name but a field word in a direct chat, the chat's person
  (Asker's Source.Person, recall.go:89). Resolved -> GET /v1/facts?subject&field&aud&boundary&current=1&limit=20.
- Run beside the search with 150 ms; late -> skipped. Results pass `allowed` (recall.go:248) like any other, go first labelled
  exact (at most 3), deduplicated by path#section against the search. If GitLoom's own facts lane is on (GITLOOM_FACTS_LANE),
  KARMAX does not add its own.

## 4. Shadow
shadow writes nothing new and changes no answer. After today's decision, a bounded goroutine asks the check and logs
`memory: factcheck (shadow)` with counts only: today's outcome (new, same, replaced, linked) x check's verdict, subject
resolved or topic, kind, timeouts/404s; at recall, whether an exact record was in today's top 5. No texts, no slugs.
One daily line sums them. Cost: one more request per save (rules < 50 ms; one embed ~380 ms on GitLoom's side, no model call
in KARMAX), one GET per recall that names a subject. Judged on one day of real traffic before on.

## 5. What goes, what stays (once on and the notes are moved)
- Goes: near's semantic search for candidates (reconcile.go:509-530) and inTheWords (reconcile.go:157): the check does both.
  memmerge's 3-hourly pass (runtime.go:961) for typed records; it stays for untyped notes until they are moved, then off.
  Outbox read-back for fact rows once POST /v1/facts returns the commit (it stays for /v1/memories).
- Stays: the decision model; queuedNear; sameReach; the end rules (again); history instead of in-place replacement
  (reconcile.go:60-66, KARMAX_MEMORY_RECONCILE=merge stays for measuring only); the facts track's own compare.

## 6. Moving the notes, phases, risks
- Moving: GitLoom's POST /v1/facts/plan writes a plan file only; KARMAX fills the needs_judgement entries (decision model,
  same sameReach filter) into the plan; the operator reads the plan; apply only by their word, per subject, revertible.
- Phases (each <= 2 days, tests without model calls, fake GitLoom via httptest, only touched packages' tests run):
  1. Record builder from MemoryEntry/Claim + registers for company/project + switch. Test: table of entries -> records.
     Measure: share of recorded synthetic entries with a slug subject.
  2. Check client + capability (404) + shadow log. Test: each verdict, 404 -> off, timeout -> today. Measure: a shadow day.
  3. Registers in the store: people as their folders resolve them, the operator, companies, projects, groups, topics;
     seeding; `karmax memory subjects`; read from a table in memory. Measure: known=<type> against unresolved.
  4. Prompts/params: field, subject_type, kind in extract/capture/ingest, asked only with fields or on, because
     a longer prompt can change what is saved. Test:
     parsers on fixed outputs; off and shadow: every prompt and schema as before (goldens). Measure: shadow share with a field.
     The chat facts track, mail and automemory still go by rule alone.
  Not built yet:
  5. On: save order + outbox seen_version/409. Test: two concurrent new -> one re-judge -> same; down -> today. Measure:
     duplicates written per day, save p50.
  6. Exact read at recall. Test: name+field -> rank 1; aud filter holds. Measure: hit@5 on a fixed question set, recall p50.
  7. Plan for moving the notes, no apply. Measure: duplicate clusters, files per subject; operator decides.
- Risks: a wrong slug merges two people (never guessed; ambiguity -> topic + unresolved); the field list drifting between
  KARMAX and GitLoom (GitLoom owns it, KARMAX reads it); undated facts -> many contradicts -> more Jev calls (counted in
  shadow); the operator-only replace rule not expressible in aud; the gitloom-go SDK (v0.6.1, go.mod:6) has no /v1/facts.
