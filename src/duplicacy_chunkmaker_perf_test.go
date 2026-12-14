// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com

package duplicacy

import (
	"bytes"
	crypto_rand "crypto/rand"
	"testing"

	minio_blake2 "github.com/minio/blake2b-simd"
	"golang.org/x/crypto/blake2b"
)

func referenceSplitChunks(content []byte, minSize, avgSize, maxSize int, randomTable [256]uint64) [][]byte {
	hashMask := uint64(avgSize - 1)
	var chunks [][]byte
	pos := 0
	for pos < len(content) {
		rem := len(content) - pos
		if rem <= minSize {
			chunks = append(chunks, content[pos:])
			break
		}
		var sum uint64
		for i := 0; i < minSize; i++ {
			sum = rotateLeftByOne(sum) ^ randomTable[content[pos+i]]
		}
		if (sum & hashMask) == 0 {
			chunks = append(chunks, content[pos:pos+minSize])
			pos += minSize
			continue
		}
		end := pos + minSize
		for end < len(content) && (end-pos) < maxSize {
			sum = rotateLeftByOne(sum) ^ rotateLeft(randomTable[content[end-minSize]], uint(minSize)) ^ randomTable[content[end]]
			end++
			if (sum & hashMask) == 0 {
				break
			}
		}
		chunks = append(chunks, content[pos:end])
		pos = end
	}
	return chunks
}

func TestChunkMakerEquivalence(t *testing.T) {
	configs := []struct {
		min, avg, max, size int
	}{
		{16, 32, 64, 4096},
		{1 << 20, 4 << 20, 16 << 20, 12 << 20},
	}

	for _, cfg := range configs {
		content := make([]byte, cfg.size)
		crypto_rand.Read(content)

		config := CreateConfig()
		config.CompressionLevel = DEFAULT_COMPRESSION_LEVEL
		config.MinimumChunkSize = cfg.min
		config.AverageChunkSize = cfg.avg
		config.MaximumChunkSize = cfg.max
		config.ChunkSeed = []byte("duplicacy")

		maker := CreateFileChunkMaker(config, false)
		expected := referenceSplitChunks(content, cfg.min, cfg.avg, cfg.max, maker.randomTable)

		var got [][]byte
		collect := func(c *Chunk) {
			got = append(got, append([]byte(nil), c.GetBytes()...))
			config.PutChunk(c)
		}
		maker.AddData(bytes.NewReader(content), collect)
		maker.AddData(nil, collect)

		if len(got) != len(expected) {
			t.Fatalf("cfg=%+v: got %d chunks, expected %d", cfg, len(got), len(expected))
		}
		for i := range got {
			if !bytes.Equal(got[i], expected[i]) {
				t.Fatalf("cfg=%+v: chunk %d length %d != expected %d", cfg, i, len(got[i]), len(expected[i]))
			}
		}
	}
}

func BenchmarkChunkMaker(b *testing.B) {
	data := make([]byte, 16*1024*1024)
	crypto_rand.Read(data)

	config := CreateConfig()
	config.CompressionLevel = DEFAULT_COMPRESSION_LEVEL
	config.MinimumChunkSize = 1 << 20
	config.AverageChunkSize = 4 << 20
	config.MaximumChunkSize = 16 << 20
	config.ChunkSeed = []byte("duplicacy")

	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		maker := CreateFileChunkMaker(config, true)
		maker.AddData(bytes.NewReader(data), func(c *Chunk) {})
		maker.AddData(nil, func(c *Chunk) {})
	}
}

func TestBlake2bEquivalence(t *testing.T) {
	payload := make([]byte, 128*1024)
	crypto_rand.Read(payload)

	keys := [][]byte{nil, DEFAULT_KEY, []byte("0123456789abcdef0123456789abcdef")}
	for _, key := range keys {
		wantH, err := minio_blake2.New(&minio_blake2.Config{Size: 32, Key: key})
		if err != nil {
			t.Fatalf("minio blake2.New failed: %v", err)
		}
		wantH.Write(payload)
		want := wantH.Sum(nil)

		gotH, err := blake2b.New256(key)
		if err != nil {
			t.Fatalf("blake2b.New256 failed: %v", err)
		}
		gotH.Write(payload)
		got := gotH.Sum(nil)

		if !bytes.Equal(want, got) {
			t.Fatalf("Digest mismatch for key len %d: want %x, got %x", len(key), want, got)
		}
	}
}

func BenchmarkBlake2b(b *testing.B) {
	data := make([]byte, 4*1024*1024)
	crypto_rand.Read(data)
	key := []byte("0123456789abcdef0123456789abcdef")

	b.Run("minio/unkeyed", func(b *testing.B) {
		b.SetBytes(int64(len(data)))
		for i := 0; i < b.N; i++ {
			h, _ := minio_blake2.New(&minio_blake2.Config{Size: 32})
			h.Write(data)
			h.Sum(nil)
		}
	})
	b.Run("xcrypto/unkeyed", func(b *testing.B) {
		b.SetBytes(int64(len(data)))
		for i := 0; i < b.N; i++ {
			h, _ := blake2b.New256(nil)
			h.Write(data)
			h.Sum(nil)
		}
	})
	b.Run("minio/keyed", func(b *testing.B) {
		b.SetBytes(int64(len(data)))
		for i := 0; i < b.N; i++ {
			h, _ := minio_blake2.New(&minio_blake2.Config{Size: 32, Key: key})
			h.Write(data)
			h.Sum(nil)
		}
	})
	b.Run("xcrypto/keyed", func(b *testing.B) {
		b.SetBytes(int64(len(data)))
		for i := 0; i < b.N; i++ {
			h, _ := blake2b.New256(key)
			h.Write(data)
			h.Sum(nil)
		}
	})
}
