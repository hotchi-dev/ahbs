// Package whole writes files that are either the old or the new version, also
// when the disk is full or the computer stops in between.
package whole

import (
	"errors"
	"os"
)

// Write replaces path with b.
func Write(path string, b []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path+".part", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return Finish(f, path, err)
}

// Finish gives a file that was written as path.part its name, or removes it
// when err or anything here says it is not complete.
func Finish(f *os.File, path string, err error) error {
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(path + ".part")
		return err
	}
	return os.Rename(path+".part", path)
}
