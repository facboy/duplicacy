// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com

package duplicacy

import (
	"bytes"
	crypto_rand "crypto/rand"
	"encoding/hex"
	"strings"
	"testing"

	oldlz4 "github.com/bkaradzic/go-lz4"
)

func TestLZ4CrossCompatibility(t *testing.T) {
	config := CreateConfig()
	config.MinimumChunkSize = 100
	config.MaximumChunkSize = 4 * 1024 * 1024
	config.CompressionLevel = DEFAULT_COMPRESSION_LEVEL

	incompressible := make([]byte, 4*1024*1024)
	crypto_rand.Read(incompressible)

	payloads := [][]byte{
		[]byte{},
		[]byte("hello world"),
		[]byte(strings.Repeat("duplicacy-lz4-test-", 2000)),
		incompressible,
	}

	for _, key := range [][]byte{nil, []byte("0123456789abcdef0123456789abcdef")} {
		for idx, plain := range payloads {
			// New Encrypt -> oldlz4.Decode (when unencrypted)
			chunk := CreateChunk(config, true)
			chunk.Reset(true)
			chunk.Write(plain)
			hash := chunk.GetHash()
			id := chunk.GetID()
			if err := chunk.Encrypt(key, hash, false); err != nil {
				t.Fatalf("Encrypt failed (key=%v, idx=%d): %v", len(key) > 0, idx, err)
			}
			if len(key) == 0 {
				raw := chunk.GetBytes()
				if len(raw) < 4 || string(raw[:4]) != "LZ4 " {
					t.Fatalf("Missing LZ4 header")
				}
				decoded, err := oldlz4.Decode(nil, raw[4:])
				if err != nil {
					t.Fatalf("oldlz4.Decode failed (idx=%d): %v", idx, err)
				}
				if !bytes.Equal(plain, decoded) {
					t.Fatalf("oldlz4.Decode mismatch (idx=%d)", idx)
				}
			}

			// New Encrypt -> New Decrypt
			encrypted := append([]byte(nil), chunk.GetBytes()...)
			chunk.Reset(false)
			chunk.Write(encrypted)
			if err, _ := chunk.Decrypt(key, hash); err != nil {
				t.Fatalf("Decrypt failed (key=%v, idx=%d): %v", len(key) > 0, idx, err)
			}
			if !bytes.Equal(plain, chunk.GetBytes()) || chunk.GetID() != id {
				t.Fatalf("Round-trip mismatch (key=%v, idx=%d)", len(key) > 0, idx)
			}
			config.PutChunk(chunk)

			// oldlz4.Encode -> New Decrypt (unencrypted)
			if len(key) == 0 {
				encoded, err := oldlz4.Encode(nil, plain)
				if err != nil {
					t.Fatalf("oldlz4.Encode failed (idx=%d): %v", idx, err)
				}
				c2 := CreateChunk(config, true)
				c2.Reset(false)
				c2.Write([]byte("LZ4 "))
				c2.Write(encoded)
				if err, _ := c2.Decrypt(nil, ""); err != nil {
					t.Fatalf("Decrypt of oldlz4 payload failed (idx=%d): %v", idx, err)
				}
				if !bytes.Equal(plain, c2.GetBytes()) || c2.GetID() != id {
					t.Fatalf("oldlz4 -> new Decrypt mismatch (idx=%d)", idx)
				}
				config.PutChunk(c2)
			}
		}
	}
}

func TestZstdAndZlibRoundTrip(t *testing.T) {
	levels := []int{
		-1, 1, 6,
		ZSTD_COMPRESSION_LEVEL_FASTEST,
		ZSTD_COMPRESSION_LEVEL_DEFAULT,
		ZSTD_COMPRESSION_LEVEL_BETTER,
		ZSTD_COMPRESSION_LEVEL_BEST,
	}
	payload := []byte(strings.Repeat("compressible-payload-data-", 500))
	key := []byte("0123456789abcdef0123456789abcdef")

	for _, level := range levels {
		config := CreateConfig()
		config.CompressionLevel = level
		for round := 0; round < 3; round++ {
			chunk := CreateChunk(config, true)
			chunk.Reset(true)
			chunk.Write(payload)
			hash := chunk.GetHash()
			id := chunk.GetID()
			if err := chunk.Encrypt(key, hash, false); err != nil {
				t.Fatalf("Encrypt failed (level=%d, round=%d): %v", level, round, err)
			}
			enc := append([]byte(nil), chunk.GetBytes()...)
			chunk.Reset(false)
			chunk.Write(enc)
			if err, _ := chunk.Decrypt(key, hash); err != nil {
				t.Fatalf("Decrypt failed (level=%d, round=%d): %v", level, round, err)
			}
			if !bytes.Equal(payload, chunk.GetBytes()) || chunk.GetID() != id {
				t.Fatalf("Round-trip mismatch (level=%d, round=%d)", level, round)
			}
			config.PutChunk(chunk)
		}
	}
}

func TestLoadChunks(t *testing.T) {
	s := &Snapshot{}
	h1 := strings.Repeat("ab", 32)
	h2 := "0123456789abcdef"
	if err := s.LoadChunks([]byte(`["` + h1 + `","` + h2 + `"]`)); err != nil {
		t.Fatalf("LoadChunks failed: %v", err)
	}
	if len(s.ChunkHashes) != 2 || hex.EncodeToString([]byte(s.ChunkHashes[0])) != h1 || hex.EncodeToString([]byte(s.ChunkHashes[1])) != h2 {
		t.Fatalf("Unexpected ChunkHashes: %+v", s.ChunkHashes)
	}
	if err := s.LoadChunks([]byte(`["` + strings.Repeat("zz", 32) + `"]`)); err == nil {
		t.Errorf("Expected error on invalid hex")
	}
	if err := s.LoadChunks([]byte(`[123]`)); err == nil {
		t.Errorf("Expected error on non-string element")
	}
}
