# Further performance review (storage-format compatible)

## Summary

Client-side performance candidates that leave the on-disk and remote storage formats unchanged so upstream Duplicacy clients read and write the repository identically.

None of the ten items below were rejected in prior `docs/*_perf.md` investigations:

- `ListRemoteFiles` serial prefetching (`src/duplicacy_snapshot.go:107-122`) was excluded because `docs/restore_perf.md` already measured it (23 chunks on a 250,000-file repository, below noise) and left it unimplemented.
- `docs/backup_perf.md` reports `AddData` CPU samples split as 34% BLAKE2, 16% LZ4, and 6% buzhash; candidates #3, #5, and #9 target those hotspots without parallelising the serial packing loop.

## High-impact candidates

### 1. Skip `FindChunk` before `DownloadFile` on the happy path

`ChunkOperator.DownloadChunk` (`src/duplicacy_chunkoperator.go:400-452`) calls `storage.FindChunk` (a remote `HEAD` or `stat` RPC) before `storage.DownloadFile` on every chunk download.

For storages with a single read nesting level (`FixedNesting`), derive the path with `ChunkPath(chunkID, isMetadata)` and call `DownloadFile` directly, falling back to `FindChunk` (legacy multi-level nesting, `separate-metadata` fallback to `chunks/`, or `.fsl` fossils) only on error. This halves remote RPCs for `restore`, `copy` (source side), `check -chunks`, `cat`, `diff`, `history`, and cache-miss metadata reads.

Caveat: verify per-backend `DownloadFile` retry behavior on 404/not-found so a missing or fossilized chunk does not burn retries before falling back to `FindChunk`.

### 2. Raise `http.Transport.MaxIdleConnsPerHost` for cloud backends

`S3Storage` (`src/duplicacy_s3storage.go:61-74`), `B2Client` (`src/duplicacy_b2client.go:94-96`), `WasabiStorage` (`src/duplicacy_wasabistorage.go:70`), and `WebDAVStorage` (`src/duplicacy_webdavstorage.go:37`) use `http.DefaultTransport` (`MaxIdleConnsPerHost: 2`), forcing repeated TCP+TLS handshakes when `-threads > 2`.

Clone `http.DefaultTransport` and set `MaxIdleConnsPerHost` to `max(threads, 16)`, scaling `MaxIdleConns` accordingly.

### 3. Eliminate LZ4 per-chunk allocation and copy (and evaluate `pierrec/lz4/v4`)

In `Chunk.Encrypt` (`src/duplicacy_chunk.go:347-361`) and `Chunk.Decrypt` (`src/duplicacy_chunk.go:699-711`), the slices passed to `github.com/bkaradzic/go-lz4` (`encryptedBuffer.Bytes()[offset+4:]` and `chunk.buffer.Bytes()` after `Reset()`) have `len == 0`. `go-lz4` checks `len(dst) < n` rather than `cap(dst)`, so every chunk allocates a new 4-16 MB slice (plus a 512 KB `hashTable` in `Encode`) and copies the output again via `Write(...)`.

`go-lz4` writes a 4-byte little-endian uncompressed length followed by a standard LZ4 raw block. Replacing it with `pierrec/lz4/v4` (raw block mode plus the 4-byte little-endian prefix, a pooled `Compressor`, and direct writes into the pre-grown buffer) is binary-compatible and removes both the allocations and the byte-by-byte loop. Guard with a round-trip compatibility test against `bkaradzic/go-lz4`.

### 4. Pool ZSTD and Zlib encoders/decoders

In `Chunk.Encrypt` (`src/duplicacy_chunk.go:311-346`) and `Chunk.Decrypt` (`src/duplicacy_chunk.go:713-745`), `zstd.NewWriter` and `zstd.NewReader` are created per chunk, allocating multi-MB state and spawning background goroutines (`GOMAXPROCS` by default). Pool `zstd.Encoder` and `zstd.Decoder` with `WithEncoderConcurrency(1)` and `WithDecoderConcurrency(1)` (or use goroutine-safe `EncodeAll`/`DecodeAll`).

`zlib.NewWriterLevel` allocates roughly 800 KB per chunk; pool `zlib.Writer` and `zlib.Reader` instances via `Reset`.

### 5. Optimize the inner buzhash loop in `ChunkMaker.AddData`

In `ChunkMaker.AddData` (`src/duplicacy_chunkmaker.go:284-301`), the per-byte scan:

- Executes two circular-buffer wrap-around branches per byte (`out >= bufferCapacity`, `in >= bufferCapacity`). Splitting the scan into at most two contiguous slices removes both branches and enables bounds-check elimination.
- Recomputes `rotateLeft(maker.randomTable[out], uint(maker.minimumChunkSize))` on every byte for a constant `minimumChunkSize`. Precomputing an `outTable [256]uint64` eliminates the shift and mask per byte.
- Reads and writes `maker.hashSum` through the struct pointer and checks `i == maxSize-maker.minimumChunkSize-1` on every byte instead of keeping `hashSum` in a local variable and clamping the loop bound.

Produces bit-identical chunk boundaries.

## Medium / workload-specific candidates

### 6. Buffer `EntryList` on-disk spill (`incomplete_files`)

In `EntryList.createOnDiskFile` (`src/duplicacy_entrylist.go:88-108`) and `EntryList.ReadEntries` (`src/duplicacy_entrylist.go:338-366`), `msgpack.NewEncoder(file)` and `msgpack.NewDecoder(entryList.onDiskFile)` write and read directly against an unbuffered `*os.File`. Wrap with `bufio.Writer` (flushed before `Sync`) and `bufio.Reader` to avoid per-field syscalls when large backups spill past `maximumInMemoryEntries`.

### 7. Use `os.ReadDir` in `ListEntries`

`ListEntries` (`src/duplicacy_entry.go:708-741`) calls `ioutil.ReadDir`, which issues `Lstat` on every entry before checking `nobackupFile` or filter patterns. Switching to `os.ReadDir` avoids `Lstat` for directories excluded by `.nobackup` and entries excluded by filters.

### 8. Reduce allocations in `Snapshot.LoadChunks`, erasure coding, and `Chunk` helpers

- `Snapshot.LoadChunks` (`src/duplicacy_snapshot.go:404-425`) unmarshals into `[]interface{}` and calls `hex.DecodeString` per chunk. Unmarshaling into `[]string` and decoding into a stack `[32]byte` reduces allocations.
- Erasure coding (`src/duplicacy_chunk.go:389,420-431,510-530,584`) calls `reedsolomon.New` per chunk (the encoder is reusable and goroutine-safe) and allocates a `highwayhash.New` per shard instead of using `highwayhash.Sum` or a single hasher.
- `Chunk.Reset` (`src/duplicacy_chunk.go:142-162`) allocates a new `hasher` and `checksum` instead of calling `.Reset()` on existing ones; `VerifyChecksum` (`:217`) can use `highwayhash.Sum64`; PKCS7 padding (`:373-374`) allocates two slices via `bytes.Repeat`.

### 9. Benchmark `golang.org/x/crypto/blake2b` vs `github.com/minio/blake2b-simd`

`Config.NewKeyedHasher` and `Config.NewFileHasher` (`src/duplicacy_config.go:317-372`) use `github.com/minio/blake2b-simd` (2016), which lacks arm64 SIMD assembly. `golang.org/x/crypto` is already in `go.mod` and produces identical digests. Benchmark both on amd64 and arm64 before switching.

### 10. Remove unused `chunks` slice in `Snapshot.ListRemoteFiles`

`Snapshot.ListRemoteFiles` (`src/duplicacy_snapshot.go:109-112`) builds a `chunks` slice by calling `GetChunkIDFromHash` for every entry in `snapshot.FileSequence` and never reads it. Remove the dead loop.
