# Further performance review (storage-format compatible)

## Summary

Client-side performance candidates that leave the on-disk and remote storage formats unchanged so upstream Duplicacy clients read and write the repository identically.

None of the ten items below were rejected in prior `docs/*_perf.md` investigations:

- `ListRemoteFiles` serial prefetching (`src/duplicacy_snapshot.go:107-122`) was excluded because `docs/restore_perf.md` already measured it (23 chunks on a 250,000-file repository, below noise) and left it unimplemented.
- `docs/backup_perf.md` reports `AddData` CPU samples split as 34% BLAKE2, 16% LZ4, and 6% buzhash; candidates #3, #5, and #9 target those hotspots without parallelising the serial packing loop.

## High-impact candidates

### 1. Skip `FindChunk` before `DownloadFile` on the happy path — **Implemented**

`ChunkOperator.tryDirectDownload` (`src/duplicacy_download_perf.go`) tries `ChunkPath(chunkID, isMetadata)` + `DownloadFile` directly on the first attempt of `DownloadChunk` (`src/duplicacy_chunkoperator.go`), falling back to `FindChunk` (legacy multi-level nesting, `separate-metadata` fallback to `chunks/`, or `.fsl` fossils) only on error. `B2Client.call` (`src/duplicacy_b2client.go`) returns immediately on 404 for `GET` instead of retrying.

### 2. Raise `http.Transport.MaxIdleConnsPerHost` for cloud backends — **Implemented**

`createHTTPClient(threads)` (`src/duplicacy_download_perf.go`) clones `http.DefaultTransport` with `MaxIdleConnsPerHost = max(threads, 16)` and `MaxIdleConns >= maxIdle*2`, used by `S3Storage`, `B2Client`, `WasabiStorage`, and `WebDAVStorage`.

### 3. Eliminate LZ4 per-chunk allocation and copy (and evaluate `pierrec/lz4/v4`) — **Implemented**

`Chunk.Encrypt` and `Chunk.Decrypt` (`src/duplicacy_chunk.go`, helpers in `src/duplicacy_chunk_perf.go`) use `github.com/pierrec/lz4/v4` with raw block mode, the 4-byte little-endian length prefix, a pooled `*lz4.Compressor`, and direct writes into `bytes.Buffer.AvailableBuffer()`. Guarded by `TestLZ4CrossCompatibility` in `src/duplicacy_chunk_perf_test.go` against `bkaradzic/go-lz4`.

### 4. Pool ZSTD and Zlib encoders/decoders — **Implemented**

`src/duplicacy_chunk_perf.go` pools per-level `*zstd.Encoder` (`WithEncoderConcurrency(1)`), shares a `sync.Once` `*zstd.Decoder` (`WithDecoderConcurrency(1)`), and pools `*zlib.Writer` and `zlib.Reader` instances via `Reset` for `Chunk.Encrypt` and `Chunk.Decrypt`.

### 5. Optimize the inner buzhash loop in `ChunkMaker.AddData` — **Implemented**

`ChunkMaker` (`src/duplicacy_chunkmaker.go`, helpers in `src/duplicacy_chunkmaker_perf.go`) precomputes `outTable [256]uint64` for the `minimumChunkSize` rotation, keeps `hashSum` in a local variable, clamps the loop bound, and splits the circular-buffer scan into contiguous slices to remove wrap-around branches. Guarded by `TestChunkMakerEquivalence` in `src/duplicacy_chunkmaker_perf_test.go`.

## Medium / workload-specific candidates

### 6. Buffer `EntryList` on-disk spill (`incomplete_files`) — **Implemented**

`EntryList` (`src/duplicacy_entrylist.go`) wraps `onDiskFile` and `incomplete_chunks` writes/reads in 64 KB `bufio.Writer`/`bufio.Reader` buffers, flushed before `Sync`, `Seek`, and `Close`.

### 7. Use `os.ReadDir` in `ListEntries` — **Implemented**

`ListEntries` (`src/duplicacy_entry.go`, `DirEntryCompare` in `src/duplicacy_entry_perf.go`) uses `os.ReadDir` and evaluates `nobackupFile` and `MatchPath` filters before calling `DirEntry.Info()`.

### 8. Reduce allocations in `Snapshot.LoadChunks`, erasure coding, and `Chunk` helpers — **Implemented**

- `Snapshot.LoadChunks` (`src/duplicacy_snapshot.go`) unmarshals into `[]string` and decodes 64-char hex hashes into a stack `[32]byte`.
- Erasure coding (`src/duplicacy_chunk.go`) caches `reedsolomon.Encoder` in a `sync.Map` and uses `highwayhash.Sum`.
- `Chunk.Reset` reuses existing `hasher`/`checksum` via `.Reset()`, `VerifyChecksum` uses `highwayhash.Sum64`, and PKCS7 padding uses a stack `[256]byte` array.

### 9. Benchmark `golang.org/x/crypto/blake2b` vs `github.com/minio/blake2b-simd` — **Implemented**

`BenchmarkBlake2b` on `linux/amd64` (AMD EPYC, 4 MB payload) measured `golang.org/x/crypto/blake2b` at 1153.73 MB/s unkeyed and 1219.20 MB/s keyed vs `minio/blake2b-simd` at 1116.89 MB/s unkeyed and 1111.75 MB/s keyed (and `x/crypto/blake2b` also avoids the pure-Go fallback on `arm64`). `Config.NewKeyedHasher` and `Config.NewFileHasher` (`src/duplicacy_config.go`) now use `golang.org/x/crypto/blake2b`. Guarded by `TestBlake2bEquivalence`.

### 10. Remove unused `chunks` slice in `Snapshot.ListRemoteFiles` — **Implemented**

Removed the unused `chunks` slice loop in `Snapshot.ListRemoteFiles` (`src/duplicacy_snapshot.go`).
