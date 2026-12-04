//go:build !windows

package store

import (
	"fmt"
	"os/exec"
	"runtime"
)

// Copy in a separate process. Closing a file descriptor in this process can
// release a SQLite writer's POSIX locks on the same inode.
func copyIndexFile(src, dst string) error {
	args := []string{"-f", src, dst}
	if runtime.GOOS == "darwin" {
		// macOS cp -c uses clonefile on APFS and falls back on other volumes.
		args = []string{"-fc", src, dst}
	}
	output, err := exec.Command("cp", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("copy %s: %w: %s", src, err, output)
	}
	return nil
}
