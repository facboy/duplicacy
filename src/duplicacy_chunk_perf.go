// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com

package duplicacy

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"
	"sync"

	"github.com/klauspost/compress/zstd"
	"github.com/klauspost/reedsolomon"
	"github.com/pierrec/lz4/v4"
)

var (
	erasureHashKey = make([]byte, 32)
	zeroOverhead   [16]byte
)

var lz4CompressorPool = sync.Pool{
	New: func() interface{} { return &lz4.Compressor{} },
}

var zstdEncoderPools [4]sync.Pool

func zstdSpeedLevel(level int) zstd.EncoderLevel {
	switch level {
	case ZSTD_COMPRESSION_LEVEL_FASTEST:
		return zstd.SpeedFastest
	case ZSTD_COMPRESSION_LEVEL_BETTER:
		return zstd.SpeedBetterCompression
	case ZSTD_COMPRESSION_LEVEL_BEST:
		return zstd.SpeedBestCompression
	default:
		return zstd.SpeedDefault
	}
}

func getZstdEncoder(level int) (*zstd.Encoder, error) {
	idx := level - ZSTD_COMPRESSION_LEVEL_FASTEST
	if v := zstdEncoderPools[idx].Get(); v != nil {
		return v.(*zstd.Encoder), nil
	}
	return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstdSpeedLevel(level)), zstd.WithEncoderConcurrency(1))
}

func putZstdEncoder(level int, enc *zstd.Encoder) {
	zstdEncoderPools[level-ZSTD_COMPRESSION_LEVEL_FASTEST].Put(enc)
}

var (
	zstdDecoderOnce sync.Once
	zstdDecoder     *zstd.Decoder
	zstdDecoderErr  error
)

func getZstdDecoder() (*zstd.Decoder, error) {
	zstdDecoderOnce.Do(func() {
		zstdDecoder, zstdDecoderErr = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	})
	return zstdDecoder, zstdDecoderErr
}

var (
	zlibWriterPools [11]sync.Pool
	zlibReaderPool  sync.Pool
)

var reedSolomonEncoders sync.Map

func getReedSolomonEncoder(dataShards, parityShards int) (reedsolomon.Encoder, error) {
	key := [2]int{dataShards, parityShards}
	if v, ok := reedSolomonEncoders.Load(key); ok {
		return v.(reedsolomon.Encoder), nil
	}
	enc, err := reedsolomon.New(dataShards, parityShards)
	if err != nil {
		return nil, err
	}
	actual, _ := reedSolomonEncoders.LoadOrStore(key, enc)
	return actual.(reedsolomon.Encoder), nil
}

func encodeZlib(dst *bytes.Buffer, src []byte, level int) error {
	pool := &zlibWriterPools[level+1]
	var deflater *zlib.Writer
	if v := pool.Get(); v != nil {
		deflater = v.(*zlib.Writer)
		deflater.Reset(dst)
	} else {
		deflater, _ = zlib.NewWriterLevel(dst, level)
	}
	_, err := deflater.Write(src)
	closeErr := deflater.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	pool.Put(deflater)
	return nil
}

func resetForDecompress(dst *Chunk) {
	dst.buffer.Reset()
	if dst.hasher != nil {
		dst.hasher.Reset()
	} else {
		dst.hasher = dst.config.NewKeyedHasher(dst.config.HashKey)
	}
	dst.hash = nil
}

func decodeZlib(dst *Chunk, src *bytes.Buffer) error {
	var err error
	var inflater io.ReadCloser
	if pooled := zlibReaderPool.Get(); pooled != nil {
		inflater = pooled.(io.ReadCloser)
		if err = inflater.(zlib.Resetter).Reset(src, nil); err != nil {
			inflater.Close()
			inflater = nil
		}
	}
	if inflater == nil {
		inflater, err = zlib.NewReader(src)
		if err != nil {
			return err
		}
	}

	resetForDecompress(dst)
	_, copyErr := io.Copy(dst, inflater)
	closeErr := inflater.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	zlibReaderPool.Put(inflater)
	return nil
}

func encodeZstd(dst *bytes.Buffer, src []byte, level int) error {
	dst.Write([]byte("ZSTD"))
	deflater, err := getZstdEncoder(level)
	if err != nil {
		return err
	}
	dst.Grow(deflater.MaxEncodedSize(len(src)))
	encoded := deflater.EncodeAll(src, dst.AvailableBuffer())
	putZstdEncoder(level, deflater)
	dst.Write(encoded)
	return nil
}

func decodeZstd(dst *Chunk, compressed []byte) error {
	resetForDecompress(dst)
	inflater, err := getZstdDecoder()
	if err != nil {
		return err
	}
	decompressed, err := inflater.DecodeAll(compressed[4:], dst.buffer.AvailableBuffer())
	if err != nil {
		return err
	}
	dst.buffer.Write(decompressed)
	dst.hasher.Write(dst.buffer.Bytes())
	return nil
}

func encodeLZ4(dst *bytes.Buffer, src []byte) error {
	dst.Write([]byte("LZ4 "))
	if len(src) == 0 {
		var zeroLen [4]byte
		dst.Write(zeroLen[:])
		return nil
	}
	maxBound := lz4.CompressBlockBound(len(src))
	dst.Grow(4 + maxBound)
	avail := dst.AvailableBuffer()[:4+maxBound]
	binary.LittleEndian.PutUint32(avail[:4], uint32(len(src)))
	comp := lz4CompressorPool.Get().(*lz4.Compressor)
	n, err := comp.CompressBlock(src, avail[4:])
	lz4CompressorPool.Put(comp)
	if err != nil || n == 0 {
		return fmt.Errorf("LZ4 compression error: %v", err)
	}
	dst.Write(avail[:4+n])
	return nil
}

func decodeLZ4(dst *Chunk, compressed []byte) error {
	if len(compressed) < 8 {
		return fmt.Errorf("Corrupt LZ4 header")
	}
	uncompressedLen := binary.LittleEndian.Uint32(compressed[4:8])
	if uncompressedLen > 0x7E000000 {
		return fmt.Errorf("LZ4 uncompressed size too large: %d", uncompressedLen)
	}
	resetForDecompress(dst)
	if uncompressedLen > 0 {
		dst.buffer.Grow(int(uncompressedLen))
		avail := dst.buffer.AvailableBuffer()[:uncompressedLen]
		n, err := lz4.UncompressBlock(compressed[8:], avail)
		if err != nil || n != int(uncompressedLen) {
			return fmt.Errorf("LZ4 decompression error: %v", err)
		}
		dst.buffer.Write(avail[:n])
	}
	dst.hasher.Write(dst.buffer.Bytes())
	return nil
}

func writePKCS7Padding(dst *bytes.Buffer, paddingLength int, overhead int) {
	var pad [256]byte
	for i := 0; i < paddingLength; i++ {
		pad[i] = byte(paddingLength)
	}
	dst.Write(pad[:paddingLength])
	if overhead <= len(zeroOverhead) {
		dst.Write(zeroOverhead[:overhead])
	} else {
		dst.Write(make([]byte, overhead))
	}
}
