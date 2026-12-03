package snapshot

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"syscall"
)

func attachPipes(cmd *exec.Cmd, in, out, commands, responses *os.File) error {
	for _, f := range []*os.File{commands, responses} {
		if err := syscall.SetHandleInformation(syscall.Handle(f.Fd()), syscall.HANDLE_FLAG_INHERIT, 0); err != nil {
			return err
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(in.Fd()), syscall.Handle(out.Fd())}}
	cmd.Args = slices.Insert(cmd.Args, 1, fmt.Sprintf("--remote-debugging-io-pipes=%d,%d", in.Fd(), out.Fd()))
	return nil
}
