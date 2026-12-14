// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com

package duplicacy

import "net/http"

func createHTTPClient(threads int) *http.Client {
	maxIdle := threads
	if maxIdle < 16 {
		maxIdle = 16
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = maxIdle
	if transport.MaxIdleConns < maxIdle*2 {
		transport.MaxIdleConns = maxIdle * 2
	}
	return &http.Client{Transport: transport}
}

// tryDirectDownload attempts to download the chunk from its deterministic write-level path
// so healthy chunks skip FindChunk.
func (operator *ChunkOperator) tryDirectDownload(threadIndex int, chunkID string, isMetadata bool, chunk *Chunk) (string, bool) {
	directPath, err := operator.storage.ChunkPath(chunkID, isMetadata)
	if err != nil {
		return "", false
	}
	if err = operator.storage.DownloadFile(threadIndex, directPath, chunk); err != nil {
		chunk.Reset(false)
		chunk.isMetadata = isMetadata
		return "", false
	}
	return directPath, true
}
