// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com

package duplicacy

import (
	"os"
	"path"
	"testing"
	"time"
)

// 'check -files' used to walk the file sequence twice per revision: once to sanity-check the entries, and once to
// collect the files it hashes.  Each walk re-reads and re-decodes every entry, fetching every metadata chunk of the
// sequence again -- from the storage the first time and, when the storage has a cache, from the cache the second.  The
// file list must instead be checked and collected in a single walk, which is what 'list -files' already does.
func TestCheckFilesWalksTheFileSequenceOnce(t *testing.T) {

	setTestingT(t)

	defer recovering(t)

	testDir := path.Join(os.TempDir(), "duplicacy_test", "snapshot_test")

	snapshotManager := createTestSnapshotManager(testDir)
	counting := &instrumentedStorage{FileStorage: snapshotManager.storage.(*FileStorage)}
	snapshotManager.storage = counting

	fileNames := []string{"file1", "file2", "file3", "file4"}
	fileSizes := []int64{9, 1234, 12345, 10}

	now := time.Now().Unix()
	createTestSnapshotWithFiles(snapshotManager, "vm1@host1", 1, now-3600, now, fileNames, fileSizes, "tag")

	// Capture what the check logs instead of letting it go to the test log.
	savedLogFunction := LogFunction
	capture := &logCapture{}
	LogFunction = capture.log
	defer func() {
		LogFunction = savedLogFunction
	}()

	counting.resetCounters()
	counting.resetDownloadStats()

	// A LOG_ERROR would be recorded by the capture rather than raised, so the check runs directly.
	if !snapshotManager.CheckSnapshots("vm1@host1", []int{1}, "", false, false, true, false, false, false, false, 1,
		false) {
		t.Errorf("The file check failed")
		return
	}
	if failures := capture.failures(); len(failures) > 0 {
		t.Errorf("Checking the files of the snapshot failed: %v", failures)
		return
	}

	// The file, chunk and length sequences and the content of each file are fetched once each, and never a second
	// time.  A chunk that is fetched again is served from the snapshot cache rather than from the storage, so the
	// download counts alone would not show it; the cache hits below are what the second walk leaves behind.
	downloads := counting.chunkDownloadCounts()
	if len(downloads) != len(fileNames)+3 {
		t.Errorf("Expecting the 3 sequences and the content of the %d files to be downloaded once, got %v",
			len(fileNames), downloads)
	}
	for chunkPath, count := range downloads {
		if count != 1 {
			t.Errorf("The chunk %s was downloaded %d times instead of once", chunkPath, count)
		}
	}

	// The file sequence is the only sequence whose chunks would be fetched a second time, and the second fetch is the
	// cache hit.  Any of them means the sequence was walked twice.
	if hits := capture.messages("CHUNK_CACHE"); len(hits) != 0 {
		t.Errorf("The file sequence was walked twice: %d chunks were read from the cache again", len(hits))
	}

	// The single walk must still verify every file: the hashes of the collected files are checked as before.
	verified := capture.messages("SNAPSHOT_VERIFY")
	success := "All files in snapshot vm1@host1 at revision 1 have been successfully verified"
	if len(verified) == 0 || verified[len(verified)-1] != success {
		t.Errorf("Expecting the files to be reported as verified, got %v", verified)
	}
	if corrupted := capture.messages("SNAPSHOT_HASH"); len(corrupted) != 0 {
		t.Errorf("No file should have a mismatched hash, got %v", corrupted)
	}
}

// Check reads every snapshot file of every id before it can verify the chunks those revisions reference, and that loop
// used to download them one at a time however many threads were asked for -- the same defect prune had.  The download
// reads must overlap when -threads is greater than 1, since on a storage where a read is a round trip this is the
// largest per-item cost of the command's first phase.
func TestCheckDownloadsRevisionsConcurrently(t *testing.T) {

	setTestingT(t)

	defer recovering(t)

	testDir := path.Join(os.TempDir(), "duplicacy_test", "snapshot_test")

	snapshotManager := createTestSnapshotManager(testDir)

	// Check creates its storage with the number of threads it was given, so the storage under test is created the same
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

	// A plain check reads the snapshot files and then compares the referenced chunk ids against the chunk tree; the
	// per-revision reads are what must overlap, and the per-revision chunk-sequence expansions that follow are serial.
	counting.resetDownloadStats()
	if !snapshotManager.CheckSnapshots("vm1@host1", []int{}, "", false, false, false, false, false, false, false, 4,
		false) {
		t.Errorf("CheckSnapshots failed")
		return
	}

	// A serial loop never has two revisions in flight at the same time.
	if peak := counting.peakConcurrentDownloads(); peak < 2 {
		t.Errorf("Check did not download the revisions concurrently, at most %d was in flight at a time", peak)
	}

	// The workers must stay within the thread indexes the storage was told to expect, since some backends index a
	// per-thread client or nested directory with the thread index.
	if usedThreads := counting.numberOfDownloadThreads(); usedThreads > 4 {
		t.Errorf("The storage saw %d different thread indexes, more than the 4 threads it was created with", usedThreads)
	}
}
