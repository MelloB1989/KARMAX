# Work core: fixes from the independent review

Everything stays off until `KARMAX_WORK` is set. Migrations only add. The reviewer's tests are kept in
`internal/work/independent_review*_test.go` and `internal/api/work_audience_test.go`.

|Finding|Fix|Where|
|---|---|---|
|1, 8 the map|`work_places` keeps every distinct set of keys something came in with and each boundary it has led to. A map change works out every place again and moves each event, item and note that now belongs elsewhere, in one transaction. A move that meets the same work joins it by the rules for facts. What is left behind keeps no text. Closed items follow in batches, finished by `Sweep` after a crash|`places.go`|
|2 dead owners|`Swept.Ownerless` on every sweep until a claim or `MarkTold`|`own.go`|
|3 the operator|the harness names each session in `KARMAX_WORK_ACTOR`; `karmax work` refuses the operator there; the API believes "operator" only with `KARMAX_OPERATOR_TOKEN`|`harness`, `work_cmd.go`, `api/work.go`|
|4 sleep|each lease is excused once on the first sweep after a gap; `Alive` is asked for turns; only a sweep frees a lapsed lease|`own.go`|
|5 join|`Item.OwnerMoves` names displaced and moved owners; a moved owner's epoch stays good; `Swept.Displaced` until `MarkTold`|`own.go`, `route.go`|
|6 installs|a marker row at GitLoom, claimed by version at every start; `ErrInstall`, kept in the database; `karmax work install take`|`install.go`|
|7 audience|`Reader.View`|`engine.go`|
|9 namespace, poison row|`ErrStateConfig` waits like an outage; one failing row has its own back-off|`copier.go`|
|10 two processes|the write lock is taken first; "locked" is a race, retried for a bounded time|`store/work_store.go`, `engine.go`|
|11 clock|leases are at most 24 h from now|`own.go`|
|12 scale|indexes, checked by query plan|`migrations_work.go`|
|Low|retention, bounded lengths, `ErrOff`|`engine.go`|
|Self-care|`Options.Checker`: only it closes an item whose `GoneWhen.Check` it is, or uses the reserved account|`own.go`, `keys.go`|

Then a randomised test: seeded steps, many goroutines and two processes, checked against a model after each round.
