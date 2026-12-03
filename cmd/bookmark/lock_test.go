package main

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestServeDataDirectoryLock(t *testing.T) {
	if args := slices.Index(os.Args, "--"); args >= 0 {
		os.Args = append([]string{os.Args[0]}, os.Args[args+1:]...)
		main()
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	command := func(args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestServeDataDirectoryLock$", "--"}, args...)...)
	}
	server := func(dir string) *exec.Cmd { return command("serve", "--listen", "127.0.0.1:0", "--data-dir", dir) }
	start := func(dir string) func() {
		t.Helper()
		cmd := server(dir)
		stderr, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		kill := func() {
			if cmd.ProcessState == nil {
				cmd.Process.Kill()
				cmd.Wait()
			}
		}
		t.Cleanup(kill)
		scan := bufio.NewScanner(stderr)
		for scan.Scan() {
			if strings.Contains(scan.Text(), "服务启动") {
				go io.Copy(io.Discard, stderr)
				return kill
			}
		}
		t.Fatal("service exited before taking requests")
		return nil
	}
	dir := t.TempDir()
	kill := start(dir)
	if out, err := server(dir).CombinedOutput(); err == nil || !strings.Contains(string(out), dir) || !strings.Contains(string(out), "占用") {
		t.Fatalf("second service: %v, %s", err, out)
	}
	start(t.TempDir())
	cmd := command("passwd", "--data-dir", dir)
	cmd.Stdin = strings.NewReader("reader\nlock-test-password\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("passwd: %v, %s", err, out)
	}
	kill()
	start(dir)
}
