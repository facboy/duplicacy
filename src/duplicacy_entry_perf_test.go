// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com

package duplicacy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestListEntriesWithReadDir(t *testing.T) {
	top := t.TempDir()

	if err := os.MkdirAll(filepath.Join(top, "keepdir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(top, "skipdir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(top, "nobackupdir"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"a.txt", "b.tmp", "keepdir/c.txt", "skipdir/d.txt", "nobackupdir/.nobackup", "nobackupdir/e.txt"} {
		if err := os.WriteFile(filepath.Join(top, rel), []byte(rel), 0600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Symlink("a.txt", filepath.Join(top, "link.txt"))

	patterns := []string{"-*.tmp", "-skipdir/", "+*"}
	ch := make(chan *Entry, 32)
	dirs, skipped, err := ListEntries(top, "", patterns, ".nobackup", false, ch)
	if err != nil {
		t.Fatalf("ListEntries(root) failed: %v", err)
	}
	if len(skipped) != 0 {
		t.Fatalf("Unexpected skipped files: %v", skipped)
	}
	close(ch)

	var names []string
	for e := range ch {
		names = append(names, e.Path)
	}
	// Root has a.txt, link.txt (files) then keepdir/, nobackupdir/ (dirs).
	expected := []string{"a.txt", "link.txt", "keepdir/", "nobackupdir/"}
	if len(names) != len(expected) {
		t.Fatalf("Root entries got %v, want %v", names, expected)
	}
	for i := range expected {
		if names[i] != expected[i] {
			t.Fatalf("Root entry[%d] = %q, want %q", i, names[i], expected[i])
		}
	}
	if len(dirs) != 2 {
		t.Fatalf("Expected 2 subdirs, got %d", len(dirs))
	}

	// nobackupdir has .nobackup so it returns empty.
	ch2 := make(chan *Entry, 8)
	nbDirs, _, err := ListEntries(top, "nobackupdir/", patterns, ".nobackup", false, ch2)
	if err != nil {
		t.Fatalf("ListEntries(nobackupdir) failed: %v", err)
	}
	close(ch2)
	if len(nbDirs) != 0 || len(ch2) != 0 {
		t.Errorf("Expected nobackupdir to be empty, got dirs=%d files=%d", len(nbDirs), len(ch2))
	}
}
