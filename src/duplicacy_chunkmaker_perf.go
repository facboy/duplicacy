// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com

package duplicacy

import "math/bits"

func (maker *ChunkMaker) initOutTable() {
	for i := 0; i < 256; i++ {
		maker.outTable[i] = rotateLeft(maker.randomTable[i], uint(maker.minimumChunkSize))
	}
}

// scanBuffer scans the circular buffer in contiguous slices for the next buzhash boundary or maxSize limit.
func (maker *ChunkMaker) scanBuffer(bytes int, maxSize int) (int, bool) {
	minChunkSize := maker.minimumChunkSize
	maxI := maxSize - minChunkSize
	limit := bytes
	if maxI > 0 && maxI < limit {
		limit = maxI
	}

	hashSum := maker.hashSum
	hashMask := maker.hashMask
	buf := maker.buffer
	bufCap := maker.bufferCapacity
	out := maker.bufferStart
	in := out + minChunkSize
	if in >= bufCap {
		in -= bufCap
	}

	isEOC := false
	for i := 0; i < limit; {
		seg := limit - i
		if rem := bufCap - out; rem < seg {
			seg = rem
		}
		if rem := bufCap - in; rem < seg {
			seg = rem
		}
		outSlice := buf[out : out+seg]
		inSlice := buf[in : in+seg]
		for j := 0; j < len(outSlice); j++ {
			hashSum = bits.RotateLeft64(hashSum, 1) ^ maker.outTable[outSlice[j]] ^ maker.randomTable[inSlice[j]]
			if (hashSum & hashMask) == 0 {
				bytes = i + j + 1 + minChunkSize
				isEOC = true
				break
			}
		}
		if isEOC {
			break
		}
		i += seg
		out += seg
		if out == bufCap {
			out = 0
		}
		in += seg
		if in == bufCap {
			in = 0
		}
	}
	if !isEOC && maxI > 0 && limit == maxI {
		bytes = limit + minChunkSize
		isEOC = true
	}
	maker.hashSum = hashSum
	return bytes, isEOC
}
