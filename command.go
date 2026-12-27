package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// goEnv makes local runs build as CI does: against the versions in go.mod,
// with the installed toolchain.
var goEnv = []string{"GOWORK=off", "GOTOOLCHAIN=local"}

func command(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), goEnv...)
	// Let make and docker clean up after an interrupt before they are killed.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	return cmd
}

// goWork is what GOWORK has to be to build in a project: its go.work, if any.
func goWork(root string) string {
	file := filepath.Join(root, "go.work")
	if _, err := os.Stat(file); err != nil {
		return "off"
	}
	return file
}

// output runs a command and returns what it wrote to standard output. Its
// error carries what the command wrote to standard error.
func output(ctx context.Context, dir, name string, args ...string) (string, error) {
	var stdout, stderr strings.Builder
	cmd := command(ctx, dir, name, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// each calls fn for every item, at most n at a time, and waits for them all.
func each[T any](n int, items []T, fn func(int, T)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, n)
	for i, item := range items {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			fn(i, item)
		})
	}
	wg.Wait()
}
