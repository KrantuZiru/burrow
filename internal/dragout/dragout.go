// Package dragout drags files that aren't on this computer yet into other
// programs, such as Explorer. Only Windows has it.
package dragout

import "time"

// File is a file or folder. Path has forward slashes, must be relative and
// safe, and must come after the folder it is in.
type File struct {
	Path    string
	Dir     bool
	Size    int64
	ModTime time.Time
}

// Source supplies the files. Its methods are called from several threads.
type Source interface {
	// Files may take its time, but the other program waits for it.
	Files() ([]File, error)
	// ReadAt fills b, and returns less only at the end of the file.
	ReadAt(i int, b []byte, off int64) (int, error)
	// Dropped is called when the files were let go over something that takes
	// them. Reading may start before that.
	Dropped()
	// End is called exactly once, when the other program is finished, or
	// with false if it gave up or nothing was dropped.
	End(ok bool)
}
