// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com

package duplicacy

import "os"

// DirEntryCompare sorts os.DirEntry values with files before subdirectories.
type DirEntryCompare []os.DirEntry

func (files DirEntryCompare) Len() int      { return len(files) }
func (files DirEntryCompare) Swap(i, j int) { files[i], files[j] = files[j], files[i] }
func (files DirEntryCompare) Less(i, j int) bool {
	left := files[i]
	right := files[j]

	leftDir := left.IsDir() && left.Type()&os.ModeSymlink == 0
	rightDir := right.IsDir() && right.Type()&os.ModeSymlink == 0

	if leftDir {
		if rightDir {
			return left.Name() < right.Name()
		}
		return false
	}
	if rightDir {
		return true
	}
	return left.Name() < right.Name()
}
