// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com

package duplicacy

import (
	"io/ioutil"
	"os"
	"path"
	"strings"
	"testing"
	"time"
)

// -exhaustive expands the chunk sequence of every revision it keeps, and each of those expansions is a set of metadata
// chunk downloads -- one round trip per chunk on a storage where a read is a round trip.  The expansions used to be done
// one revision at a time on the calling goroutine, so -threads did nothing for them; they must now overlap, and the
// chunk list of each revision must be the same one the serial expansion produced.
func TestPruneExpandsSequencesConcurrently(t *testing.T) {

	setTestingT(t)

	defer recovering(t)

	testDir := path.Join(os.TempDir(), "duplicacy_test", "snapshot_test")

	snapshotManager := createTestSnapshotManager(testDir)

	threadedStorage, err := CreateFileStorage(testDir, false, 4)
	if err != nil {
		t.Errorf("Failed to create the storage: %v", err)
		return
	}
	counting := &instrumentedStorage{FileStorage: threadedStorage, downloadDelay: time.Millisecond}
	snapshotManager.storage = counting

	// No snapshot cache, so that every metadata chunk of a sequence is fetched from the storage; otherwise the second
	// expansion would be served from the cache the first one filled and the downloads would not be visible here.
	snapshotManager.snapshotCache = nil

	// Every revision refers to its own set of file chunks, so every revision has its own chunk sequence, and the
	// sequences all share the single metadata chunk that holds the file list.
	now := time.Now().Unix()
	var expectedChunks []map[string]bool
	for revision := 1; revision <= 8; revision++ {
		chunkHash := uploadRandomChunk(snapshotManager, 1024)
		if chunkHash == "" {
			t.Errorf("Failed to upload a chunk")
			return
		}
		createTestSnapshot(snapshotManager, "vm1@host1", revision, now-int64(revision)*3600, now,
			[]string{chunkHash}, "tag")
	}

	// What the serial expansion produces, taken before any concurrent run so that both go through the same code path.
	revisions, err := snapshotManager.ListSnapshotRevisions("vm1@host1")
	if err != nil {
		t.Errorf("Failed to list the revisions: %v", err)
		return
	}

	var snapshots []*Snapshot
	for _, revision := range revisions {
		snapshots = append(snapshots, snapshotManager.DownloadSnapshot("vm1@host1", revision))
	}

	// Prune creates the chunk operator with the thread count it was given before it selects any chunks, so the storage
	// and the operator are set up the same way here.
	snapshotManager.CreateChunkOperator(false, false, 4, false)
	defer func() {
		snapshotManager.chunkOperator.Stop()
		snapshotManager.chunkOperator = nil
	}()

	serialChunks := snapshotManager.expandSnapshots(snapshots, 1)
	for _, chunks := range serialChunks {
		if chunks == nil {
			t.Errorf("The serial expansion returned no chunks for a snapshot")
			return
		}
		chunkSet := make(map[string]bool)
		for _, chunk := range chunks {
			chunkSet[chunk] = true
		}
		expectedChunks = append(expectedChunks, chunkSet)
	}

	// The expansion must happen on the metadata chunks, which is what the storage download count sees.
	counting.resetDownloadStats()
	concurrentChunks := snapshotManager.expandSnapshots(snapshots, 4)

	if len(concurrentChunks) != len(expectedChunks) {
		t.Errorf("Expecting %d chunk lists, got %d", len(expectedChunks), len(concurrentChunks))
		return
	}

	for i, chunkSet := range expectedChunks {
		got := make(map[string]bool)
		for _, chunk := range concurrentChunks[i] {
			got[chunk] = true
		}
		if len(got) != len(chunkSet) {
			t.Errorf("Snapshot %d: expecting %d chunks, got %d", i, len(chunkSet), len(got))
			continue
		}
		for chunk := range chunkSet {
			if !got[chunk] {
				t.Errorf("Snapshot %d: the chunk %s is missing from the concurrent expansion", i, chunk)
			}
		}
	}

	// The metadata chunk downloads of the expansions must overlap: a serial expansion never has two in flight.
	if peak := counting.peakConcurrentDownloads(); peak < 2 {
		t.Errorf("The sequences were not expanded concurrently, at most %d was in flight at a time", peak)
	}
}

// Prune reads every snapshot file of every id before it can work out which chunks are unreferenced, and that loop used
// to download them one at a time however many threads were asked for.  The download reads must overlap when -threads is
// greater than 1, since on a storage where a read is a round trip this is the largest per-item cost of the command.
func TestPruneDownloadsRevisionsConcurrently(t *testing.T) {

	setTestingT(t)

	defer recovering(t)

	testDir := path.Join(os.TempDir(), "duplicacy_test", "snapshot_test")

	snapshotManager := createTestSnapshotManager(testDir)

	// Prune creates its storage with the number of threads it was given, so the storage under test is created the same
	// way, with four threads.
	threadedStorage, err := CreateFileStorage(testDir, false, 4)
	if err != nil {
		t.Errorf("Failed to create the storage: %v", err)
		return
	}
	counting := &instrumentedStorage{FileStorage: threadedStorage, downloadDelay: time.Millisecond}
	snapshotManager.storage = counting

	chunkHash := uploadRandomChunk(snapshotManager, 1024)
	if chunkHash == "" {
		t.Errorf("Failed to upload a chunk")
		return
	}

	now := time.Now().Unix()
	for revision := 1; revision <= 8; revision++ {
		createTestSnapshot(snapshotManager, "vm1@host1", revision, now-int64(revision)*3600, now, []string{chunkHash}, "tag")
	}

	// Nothing is being deleted, so prune stops after reading the snapshot files and the only downloads made are theirs.
	counting.resetDownloadStats()
	snapshotManager.PruneSnapshots("vm1@host1", "vm1@host1", []int{}, []string{}, []string{}, false, false, []string{},
		false, false, false, 4)

	// A serial loop never has two revisions in flight at the same time.
	if peak := counting.peakConcurrentDownloads(); peak < 2 {
		t.Errorf("Prune did not download the revisions concurrently, at most %d was in flight at a time", peak)
	}

	// The workers must stay within the thread indexes the storage was told to expect, since some backends index a
	// per-thread client or nested directory with the thread index.
	if usedThreads := counting.numberOfDownloadThreads(); usedThreads > 4 {
		t.Errorf("The storage saw %d different thread indexes, more than the 4 threads it was created with", usedThreads)
	}
}

// A revision that did not change its file list or chunk list shares the chunk sequence of the revision before it; a run
// of such revisions stores one sequence and references it from all of them.  Expanding each of them separately would
// fetch that sequence once per revision -- concurrently, so the snapshot cache would not spare it -- which is exactly
// what the cache used to absorb.  A shared sequence must therefore be expanded once, however many threads were asked for.
func TestSharedSequenceIsExpandedOnce(t *testing.T) {

	setTestingT(t)

	defer recovering(t)

	testDir := path.Join(os.TempDir(), "duplicacy_test", "snapshot_test")

	snapshotManager := createTestSnapshotManager(testDir)

	threadedStorage, err := CreateFileStorage(testDir, false, 4)
	if err != nil {
		t.Errorf("Failed to create the storage: %v", err)
		return
	}
	counting := &instrumentedStorage{FileStorage: threadedStorage, downloadDelay: time.Millisecond}
	snapshotManager.storage = counting

	// No snapshot cache: the cache would also fold the repeated reads of a shared sequence, so it has to be out of the
	// way for the download count to measure the grouping itself.
	snapshotManager.snapshotCache = nil

	// Every revision refers to the same file chunk, so every revision has the same chunk sequence: the file chunk, the
	// chunk sequence and the length sequence are all stored once and shared by all of them.
	chunkHash := uploadRandomChunk(snapshotManager, 1024)
	if chunkHash == "" {
		t.Errorf("Failed to upload a chunk")
		return
	}

	now := time.Now().Unix()
	for revision := 1; revision <= 8; revision++ {
		createTestSnapshot(snapshotManager, "vm1@host1", revision, now-int64(revision)*3600, now,
			[]string{chunkHash}, "tag")
	}

	revisions, err := snapshotManager.ListSnapshotRevisions("vm1@host1")
	if err != nil {
		t.Errorf("Failed to list the revisions: %v", err)
		return
	}

	var snapshots []*Snapshot
	for _, revision := range revisions {
		snapshots = append(snapshots, snapshotManager.DownloadSnapshot("vm1@host1", revision))
	}

	snapshotManager.CreateChunkOperator(false, false, 4, false)
	defer func() {
		snapshotManager.chunkOperator.Stop()
		snapshotManager.chunkOperator = nil
	}()

	counting.resetDownloadStats()
	chunkLists := snapshotManager.expandSnapshots(snapshots, 4)

	if len(chunkLists) != len(snapshots) {
		t.Errorf("Expecting %d chunk lists, got %d", len(snapshots), len(chunkLists))
		return
	}

	// Every revision must still be told about every chunk it references, even though only one expansion was done:
	// the chunk sequence chunk and the file chunk.
	for i, chunks := range chunkLists {
		if len(chunks) != 2 {
			t.Errorf("Snapshot %d: expecting 2 chunks, got %d", i, len(chunks))
		}
	}

	// The shared metadata chunk must have been fetched from the storage once, not once per revision.
	downloads := counting.chunkDownloadCounts()
	metadataDownloads := 0
	for filePath, count := range downloads {
		if count > 1 {
			t.Errorf("The chunk %s was downloaded %d times; a shared sequence must be expanded once", filePath, count)
		}
		metadataDownloads += count
	}

	if metadataDownloads != 1 {
		t.Errorf("Expecting the single shared metadata chunk to be downloaded once, got %d downloads", metadataDownloads)
	}
}

// Unlike the chunk cache, the cached snapshot files, fossil collections and verified-chunk list are read back
// without any check on the content, so those writes must stay durable -- which is why only the chunk cache is
// written through FileStorage.UploadFileNoSync.  This test records how each of the three behaves when its cache
// entry is torn, so that the reason the durable default was kept for them is not lost: a torn snapshot file or
// fossil collection is an error the command reports and stops on, while the verified-chunk list is only a record of
// work already done and is rebuilt by verifying again.
//
// The tears are made by truncating the cached files directly rather than by crashing, so this does not depend on
// how the files were written; it documents the reading side, which is what the no-fsync decision was based on.
func TestCorruptNonChunkCacheEntries(t *testing.T) {

	setTestingT(t)

	testDir := path.Join(os.TempDir(), "duplicacy_test", "corrupt_nonchunk_cache_test")

	snapshotManager := createTestSnapshotManager(testDir)
	// A storage that needs a cache is the one whose snapshot files are cached and read back.
	snapshotManager.storage.(*FileStorage).isCacheNeeded = true

	chunkHash := uploadRandomChunk(snapshotManager, 1024)
	if chunkHash == "" {
		t.Errorf("Failed to upload a chunk")
		return
	}

	now := time.Now().Unix()
	createTestSnapshot(snapshotManager, "vm1@host1", 1, now-3600, now, []string{chunkHash}, "tag")

	cachedSnapshotPath := path.Join(snapshotManager.snapshotCache.storageDir, "snapshots", "vm1@host1", "1")
	if _, err := os.Stat(cachedSnapshotPath); err != nil {
		t.Errorf("The snapshot file was not added to the cache: %v", err)
		return
	}

	// Capture the log instead of letting an error fail the test through setTestingT.  Note that this also stops
	// LOG_ERROR from aborting the command the way it does in production, so a case that reports an error and then
	// returns continues to run here; that is what lets the test observe the failure and still clean up after it.
	savedLogFunction := LogFunction
	capture := &logCapture{}
	LogFunction = capture.log
	defer func() {
		LogFunction = savedLogFunction
	}()

	// A snapshot that is still readable must come back without an error.
	if snapshot := snapshotManager.DownloadSnapshot("vm1@host1", 1); snapshot == nil {
		t.Errorf("Failed to download an intact cached snapshot")
		return
	}
	if failures := capture.failures(); len(failures) > 0 {
		t.Errorf("Reading an intact cached snapshot failed: %v", failures)
		return
	}

	// Truncate the cached snapshot file to simulate a write torn by a crash.  Nothing verifies it, so the parse is
	// what catches it; the failure must be reported, not papered over.
	if err := os.Truncate(cachedSnapshotPath, 20); err != nil {
		t.Errorf("Failed to truncate the cached snapshot %s: %v", cachedSnapshotPath, err)
		return
	}

	if snapshot := snapshotManager.DownloadSnapshot("vm1@host1", 1); snapshot != nil {
		t.Errorf("A torn cached snapshot file was accepted instead of reported")
	}
	parseFailures := capture.messages("SNAPSHOT_PARSE")
	if len(parseFailures) == 0 {
		t.Errorf("A torn cached snapshot file did not produce a SNAPSHOT_PARSE error")
	}

	// The entry is unusable, so remove it to give the rest of the test a clean cache; a later download then falls
	// back to the storage, which is the recovery a user gets in practice.
	if err := os.Remove(cachedSnapshotPath); err != nil {
		t.Errorf("Failed to remove the torn cached snapshot %s: %v", cachedSnapshotPath, err)
		return
	}

	// The same for a fossil collection, which prune reads back and parses before it acts on it.
	collectionPath := path.Join(snapshotManager.snapshotCache.storageDir, "fossils", "1")
	if err := os.MkdirAll(path.Dir(collectionPath), 0700); err != nil {
		t.Errorf("Failed to create the fossil collection directory: %v", err)
		return
	}
	if err := ioutil.WriteFile(collectionPath, []byte(`{"last_revisions":{},"deleted_revisions":{}`), 0600); err != nil {
		t.Errorf("Failed to write a torn fossil collection: %v", err)
		return
	}

	// prune must fail rather than proceed on a collection it could not read.
	if success := snapshotManager.PruneSnapshots("vm1@host1", "vm1@host1", []int{}, []string{}, []string{},
		false, false, []string{}, false, false, false, 1); success {
		t.Errorf("PruneSnapshots succeeded despite a torn fossil collection")
	}
	// Match on the message, not just the log id: FOSSIL_COLLECT is also used for the "Fossil collection N found"
	// info line, so an id-only check would pass even without the failure.
	collectionFailures := 0
	for _, message := range capture.messages("FOSSIL_COLLECT") {
		if strings.Contains(message, "Failed to load the fossil collection file") {
			collectionFailures++
		}
	}
	if collectionFailures == 0 {
		t.Errorf("A torn fossil collection did not report that it could not be loaded")
	}

	// The verified-chunk list is the third cached file that is read back unverified.  Unlike the other two it is
	// only a cache of work already done, so 'check -chunks' recovers from a torn copy by verifying the chunks
	// again rather than failing; that is what keeps it harmless to lose.
	verifiedChunksPath := path.Join(snapshotManager.snapshotCache.storageDir, "verified_chunks")
	if err := ioutil.WriteFile(verifiedChunksPath, []byte(`{"aaaaaaaa":1}`), 0600); err != nil {
		t.Errorf("Failed to write the verified chunks file: %v", err)
		return
	}
	if err := os.Truncate(verifiedChunksPath, 5); err != nil {
		t.Errorf("Failed to truncate the verified chunks file %s: %v", verifiedChunksPath, err)
		return
	}

	// checkFiles=false, checkChunks=true: the verified chunks file is only read when chunks are being checked.
	if !snapshotManager.CheckSnapshots("vm1@host1", []int{1}, "", false, false, false, true,
		false, false, false, 1, false) {
		t.Errorf("CheckSnapshots failed because of a torn verified chunks file")
	}
	// As above, match the message rather than the log id: SNAPSHOT_VERIFY also carries info lines.
	parseWarnings := 0
	for _, message := range capture.messages("SNAPSHOT_VERIFY") {
		if strings.Contains(message, "Failed to parse the file containing verified chunks") {
			parseWarnings++
		}
	}
	if parseWarnings == 0 {
		t.Errorf("A torn verified chunks file did not report that it could not be parsed")
	}
}
