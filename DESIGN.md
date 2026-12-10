# weave: a sync engine from first principles

Working name. Goals, in order: never lose data, every device converges to the
same state, cost proportional to what changed. Constraints: the cloud is dumb
storage (S3/WebDAV), end-to-end encryption, devices may be offline for weeks.

## Model

- **Objects** (`o/<hash>`): immutable, named by SHA-256. Blob, Tree (one
  directory, a Merkle tree), Commit (tree + parent commits).
- **Heads** (`heads/<device>/<gen>-<hash>`): each device appends pointers to
  its own latest commit. No key is ever overwritten, so there is no lock and
  no lost update, on any backend.
- **Order** comes from the commit graph. A commit's `Time` is a hybrid logical
  clock used only to break ties between concurrent edits.
- **Sync** = commit local edits, fetch other heads, merge the frontier in hash
  order, apply to the worktree, push objects then the head pointer.
- **Merge commits are deterministic**: no device, no wall clock, parents
  sorted. Two devices merging the same pair produce the same object, so
  concurrent merges cannot ping-pong.
- **Conflicts**: per file, three-way against the merge base (recursive for
  criss-cross). Typed mergers by extension; an edit beats a deletion; when
  nothing can merge, the later commit wins and the other version is recorded
  as a `Loser` and stays reachable in history.

## Documents: a block CRDT

A `.sy` document is the result of a set of operations (`put`, `move`, `del`
on blocks, addressed by block ID). Operations are totally ordered by
(Lamport, device); each batch carries a version vector, so "did A see B" is
decidable. Materializing a set is a pure function: sort, replay, skip a move
that would create a loop, and ignore a deletion that did not see an edit to
that block or anything beneath it. Sibling order uses fractional position
strings. Two devices with the same set hold the same bytes; merging is set
union.

Operations do not need the editor's cooperation: `Ingest` diffs the document
on disk against what the set describes and emits the operations. When the
kernel later hands over its transactions directly, they enter the same set.

Batches travel as files in the commit tree under `.weave/ops/<docID>/`, never
written to the worktree. The ordinary tree merge unions them, transfer and
dedup come for free, and the document ID (root block ID) is independent of
the file path. At merge time the engine checks that each side's operations
really render to that side's file; if not (something edited without
recording), the three-way merge takes over and the next edit re-aligns the
operations.

## Status

- [x] store (mem, dir), objects, commit graph, per-device heads
- [x] sync with deterministic three-way merge; randomized simulation test
- [x] `.sy` block-level three-way merge (JSON node tree keyed by block ID)
- [x] directory worktree: stat cache, guarded apply, crash recovery
- [x] block CRDT for `.sy`, integrated in sync through sidecar batches
- [x] live sync: relay announces news, devices sync within a fraction of a second
- [ ] carry the op batches on the relay itself, for delivery before upload
- [x] text inside a block: concurrent edits merge character by character; a true collision keeps the later edit and flags the block
- [ ] formatting-aware rich text merge (styled spans are single tokens today)
- [x] a document moved on one device and edited on another: the edit follows the move
- [x] databases (attribute views) and other JSON: keyed three-way merge by row, cell, column, view
- [ ] op-set compaction once all devices have seen a prefix
- [x] change-proportional commit, merge, apply and transfer (tree differences; a parent the other side has bounds what is sent)
- [x] a document's first operation batch is the document itself (no second copy)
- [x] client-side encryption of the remote (`store.Sealed`)
- [ ] content-defined chunking and packs (large files are one object; many small objects are many requests)
- [ ] S3 / WebDAV backends
- [ ] history pruning / GC
