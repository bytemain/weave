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

## Status

- [x] store (mem, dir), objects, commit graph, per-device heads
- [x] sync with deterministic three-way merge; randomized simulation test
- [ ] `.sy` block-level merge (JSON node tree keyed by block ID)
- [ ] attribute view (database) row/cell merge
- [ ] directory worktree: stat cache, atomic apply with journal
- [ ] content-defined chunking, packs, Merkle-descending diff and transfer
- [ ] encryption
- [ ] op log + tree CRDT for blocks, live relay, text CRDT inside blocks
- [ ] history pruning / GC
