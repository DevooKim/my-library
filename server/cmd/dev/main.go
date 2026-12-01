// Development supervisor for macOS and Linux; each child gets its own process group.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	// Login is always on. Only names are reported; values stay in .env/the environment.
	var missing []string
	for _, key := range []string{"APP_PASSWORD", "SESSION_SECRET"} {
		if os.Getenv(key) == "" {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("set %s in the repo-root .env (or the environment) before make dev", strings.Join(missing, ", "))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	tmp, err := os.MkdirTemp("", "my-library-dev-")
	if err != nil {
		return fmt.Errorf("create temporary directory: %w", err)
	}
	defer os.RemoveAll(tmp)
	binary := filepath.Join(tmp, "my-library")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "./cmd/my-library")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("build server: %w", err)
	}
	children := []*exec.Cmd{
		exec.Command(binary),
		exec.Command("pnpm", "--dir", "../web", "dev", "--host", "127.0.0.1", "--port", "5173", "--strictPort"),
	}
	done := make(chan error, len(children))
	started := []*exec.Cmd{}
	defer func() {
		// Signal groups, not just pnpm: Vite may be a grandchild process.
		for _, child := range started {
			_ = syscall.Kill(-child.Process.Pid, syscall.SIGTERM)
		}
		timer := time.AfterFunc(3*time.Second, func() {
			for _, child := range started {
				_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
			}
		})
		defer timer.Stop()
		for range started {
			<-done
		}
	}()
	for _, child := range children {
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := child.Start(); err != nil {
			return fmt.Errorf("start %s: %w", child.Path, err)
		}
		started = append(started, child)
		go func() { done <- child.Wait() }()
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-done:
		// Cleanup consumes one completion per child, including this one.
		done <- err
		if err != nil {
			return fmt.Errorf("development process exited: %w", err)
		}
		return fmt.Errorf("development process exited unexpectedly")
	}
}
