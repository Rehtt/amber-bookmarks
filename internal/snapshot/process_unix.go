//go:build unix

package snapshot

import (
	"os"
	"os/exec"
)

func attachPipes(cmd *exec.Cmd, in, out, _, _ *os.File) error {
	cmd.ExtraFiles = []*os.File{in, out}
	return nil
}
