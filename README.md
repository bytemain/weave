# weave

An experimental sync engine for [SiYuan](https://github.com/siyuan-note/siyuan)
workspaces, written to find out how far block-level merging can go. Pure Go,
no third-party dependencies.

**Status: prototype.** It is a proving ground for ideas we would like to
contribute to SiYuan's own sync (`siyuan-note/dejavu`), not a replacement for
it. Do not point it at data you have no other copy of.

## What is in here

| Package | What it does |
| --- | --- |
| `symerge` | Pure merge functions. `Merge(base, first, second)` merges two versions of a `.sy` document block by block; `MergeJSON` does the same for attribute views and other keyed JSON. Also a block CRDT (operations, not snapshots) that can merge text inside one paragraph. |
| `core` | The engine: content-addressed objects, a commit graph, lock-free per-device heads, deterministic merges, crash-safe apply. |
| `store` | Storage interface, a directory backend, and client-side encryption (`Sealed`). |
| `relay`, `live` | A tiny SSE relay and the loop that syncs within a fraction of a second of an edit. |
| `cmd/weave` | Command line: `weave sync`, `weave watch`, `weave relay`. |

`symerge.Merge` and `symerge.MergeJSON` depend on nothing else in this
repository and can be used on their own:

```go
// base is the common ancestor (may be nil); first wins a true conflict.
// ok=false: could not merge structurally, treat as a file-level conflict.
// lossy=true: merged, but both sides changed the same block and second's
// change to it is not in the result.
merged, lossy, ok := symerge.Merge(base, first, second)
```

[DESIGN.md](DESIGN.md) describes the model and what is and is not done.

## Numbers

20,000 documents plus 1,000 attachments (231 MB), a local directory as the
remote, one run each on a shared 8-core VM, so read them as rough. dejavu is
its master of 2026-12-10 with encryption and compression on; weave ran
without encryption.

| | weave | dejavu |
| --- | --- | --- |
| Sync with nothing changed | 0.6 s, 2 requests | 0.4 s, 2 downloads |
| Sync after editing one document | 0.6-1.3 s, 10 uploads | 1.0 s, 6 uploads, 12 downloads |
| Another device pulls that edit | 0.8-1.3 s, 19 downloads | 1.0 s, 12 downloads, 3 uploads |
| First upload | 46-74 s, 21 k objects | 66 s, 42 k objects |
| New device, full download | 34-61 s, 22 k downloads | 131 s, 42 k downloads |
| Remote size | 239 MB | 264 MB |

Day-to-day sync is not faster than dejavu, which is already good at it. What
weave adds is in merging: two devices editing the same document lose nothing,
there is no cloud lock, and an interrupted sync resumes.

`symerge.Merge` on real documents (26 KB on average): about 10 ms each
(`go test ./symerge -bench Merge`).

## Try it

```sh
go test ./...
go build -o weave ./cmd/weave
./weave sync -data ./notes-a -state ./state-a -remote ./remote -device a
./weave sync -data ./notes-b -state ./state-b -remote ./remote -device b
```

## Authorship

Written by an AI agent (Claude Fable 5.2) working for @bytemain.

## License

MIT, see [LICENSE](LICENSE). The documents under `symerge/testdata` come from
the SiYuan user guide and remain under SiYuan's own license (AGPL-3.0); they
are used only as test fixtures.
