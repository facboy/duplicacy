// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com

package duplicacy

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestB2Get404DoesNotRetry(t *testing.T) {
	setTestingT(t)
	defer recovering(t)

	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"not_found","message":"no such file"}`))
	}))
	defer server.Close()

	client := &B2Client{
		HTTPClient:         server.Client(),
		BucketName:         "bucket",
		DownloadURL:        server.URL,
		AuthorizationToken: "token",
		MaximumRetries:     3,
	}

	_, _, err := client.DownloadFile(0, "chunks/00/missing")
	if err == nil {
		t.Fatalf("Expected error on 404 GET")
	}
	if requests != 1 {
		t.Errorf("Expected 1 request on 404 GET, got %d", requests)
	}
}

func TestDownloadChunkSkipsFindChunk(t *testing.T) {
	setTestingT(t)
	defer recovering(t)

	testDir := t.TempDir()
	base, err := CreateFileStorage(testDir, false, 1)
	if err != nil {
		t.Fatalf("CreateFileStorage failed: %v", err)
	}
	base.SetDefaultNestingLevels([]int{1, 0}, 1)
	storage := &instrumentedStorage{FileStorage: base}
	storage.DerivedStorage = storage

	config := CreateConfig()
	config.MinimumChunkSize = 100
	config.chunkPool = make(chan *Chunk, 8)

	uploadChunk := func(payload []byte) (string, string) {
		chunk := CreateChunk(config, true)
		chunk.Reset(true)
		chunk.Write(payload)
		hash := chunk.GetHash()
		id := chunk.GetID()
		if err := chunk.Encrypt(config.ChunkKey, hash, false); err != nil {
			t.Fatalf("Encrypt failed: %v", err)
		}
		chunkPath, err := storage.ChunkPath(id, false)
		if err != nil {
			t.Fatalf("ChunkPath failed: %v", err)
		}
		if err := storage.UploadFile(0, chunkPath, chunk.GetBytes()); err != nil {
			t.Fatalf("UploadFile failed: %v", err)
		}
		config.PutChunk(chunk)
		return hash, id
	}

	op := CreateChunkOperator(config, storage, nil, false, false, 1, false)
	defer op.Stop()

	// 1. Normal chunk at writeLevel: FindChunk is not called.
	normalHash, normalID := uploadChunk([]byte("normal chunk payload"))
	atomic.StoreInt64(&storage.findChunkCalls, 0)
	if got := op.Download(normalHash, 0, false); got == nil || got.GetID() != normalID {
		t.Fatalf("Failed to download normal chunk %s", normalID)
	} else {
		config.PutChunk(got)
	}
	if calls := atomic.LoadInt64(&storage.findChunkCalls); calls != 0 {
		t.Errorf("Expected 0 FindChunk calls for normal chunk, got %d", calls)
	}

	// 2. Fossil chunk: direct download misses, falls back to FindChunk and succeeds.
	fossilHash, fossilID := uploadChunk([]byte("fossil chunk payload"))
	fossilPath, err := storage.ChunkPath(fossilID, false)
	if err != nil {
		t.Fatalf("ChunkPath failed: %v", err)
	}
	if err := storage.MoveFile(0, fossilPath, fossilPath+".fsl"); err != nil {
		t.Fatalf("MoveFile failed: %v", err)
	}
	atomic.StoreInt64(&storage.findChunkCalls, 0)
	if got := op.Download(fossilHash, 0, false); got == nil || got.GetID() != fossilID {
		t.Fatalf("Failed to download fossil chunk %s", fossilID)
	} else {
		config.PutChunk(got)
	}
	if calls := atomic.LoadInt64(&storage.findChunkCalls); calls == 0 {
		t.Errorf("Expected FindChunk fallback for fossil chunk, got 0 calls")
	}

	// 3. Legacy-nested chunk (level 0 while writeLevel is 1): falls back to FindChunk and succeeds.
	legacyHash, legacyID := uploadChunk([]byte("legacy nested chunk payload"))
	writePath, err := storage.ChunkPath(legacyID, false)
	if err != nil {
		t.Fatalf("ChunkPath failed: %v", err)
	}
	if err := storage.MoveFile(0, writePath, "chunks/"+legacyID); err != nil {
		t.Fatalf("MoveFile failed: %v", err)
	}
	atomic.StoreInt64(&storage.findChunkCalls, 0)
	if got := op.Download(legacyHash, 0, false); got == nil || got.GetID() != legacyID {
		t.Fatalf("Failed to download legacy-nested chunk %s", legacyID)
	} else {
		config.PutChunk(got)
	}
	if calls := atomic.LoadInt64(&storage.findChunkCalls); calls == 0 {
		t.Errorf("Expected FindChunk fallback for legacy-nested chunk, got 0 calls")
	}
}

func TestCreateHTTPClient(t *testing.T) {
	defaultMaxIdle := http.DefaultTransport.(*http.Transport).MaxIdleConnsPerHost

	c4 := createHTTPClient(4)
	t4 := c4.Transport.(*http.Transport)
	if t4.MaxIdleConnsPerHost != 16 {
		t.Errorf("Expected MaxIdleConnsPerHost=16 for 4 threads, got %d", t4.MaxIdleConnsPerHost)
	}

	c32 := createHTTPClient(32)
	t32 := c32.Transport.(*http.Transport)
	if t32.MaxIdleConnsPerHost != 32 {
		t.Errorf("Expected MaxIdleConnsPerHost=32 for 32 threads, got %d", t32.MaxIdleConnsPerHost)
	}
	if t32.MaxIdleConns < 64 {
		t.Errorf("Expected MaxIdleConns>=64 for 32 threads, got %d", t32.MaxIdleConns)
	}

	if got := http.DefaultTransport.(*http.Transport).MaxIdleConnsPerHost; got != defaultMaxIdle {
		t.Errorf("http.DefaultTransport.MaxIdleConnsPerHost was mutated to %d", got)
	}
}
