package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	envMarker = "SANDBOX_CHILD_PROCESS"
)

// Config defines the sandbox configuration
type Config struct {
	Name           string
	MemoryLimit    int64 // bytes
	CPUQuota       int64 // microseconds
	CPUPeriod      int64 // microseconds
	DisableNetwork bool
	TimeLimit      time.Duration
	RootFS         string   // Path to the root filesystem (optional)
	Mounts         []Mount  // List of bind mounts
	WorkDir        string   // Working directory inside the sandbox
	Env            []string // Environment variables (e.g. "KEY=VALUE")
	Uid            int      // User ID to run the process as
	Gid            int      // Group ID to run the process as
}

// Mount defines a bind mount
type Mount struct {
	Source   string
	Target   string
	ReadOnly bool
}

// Sandbox represents an isolated environment
type Sandbox struct {
	Config Config
	Cgroup *Cgroup
}

// childPayload is the data passed to the child process via pipe
type childPayload struct {
	Config  Config
	Command string
	Args    []string
}

// init checks if we are running as a sandbox child and executes the payload if so.
func init() {
	if os.Getenv(envMarker) == "1" {
		runChild()
		os.Exit(0)
	}
}

// New creates a new Sandbox instance and initializes the cgroup
func New(cfg Config) (*Sandbox, error) {
	cg, err := NewCgroup(cfg.Name)
	if err != nil {
		return nil, err
	}

	if cfg.MemoryLimit > 0 {
		if err := cg.SetMemoryLimit(cfg.MemoryLimit); err != nil {
			cg.Cleanup()
			return nil, fmt.Errorf("failed to set memory limit: %w", err)
		}
	}

	if cfg.CPUQuota > 0 {
		if err := cg.SetCPULimit(cfg.CPUQuota, cfg.CPUPeriod); err != nil {
			cg.Cleanup()
			return nil, fmt.Errorf("failed to set cpu limit: %w", err)
		}
	}

	return &Sandbox{
		Config: cfg,
		Cgroup: cg,
	}, nil
}

// Run executes a command inside the sandbox using re-exec.
func (s *Sandbox) Run(stdout, stderr io.Writer, command string, args ...string) error {
	ctx := context.Background()
	if s.Config.TimeLimit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.Config.TimeLimit)
		defer cancel()
	}

	// Pipe for passing configuration to child
	r, w, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("failed to create pipe: %w", err)
	}
	defer r.Close() // Parent closes read end? No, parent closes write end. Child reads.
	// Actually, parent keeps w open, writes, then closes.
	// r is passed to child.

	// We re-exec the current binary
	selfExe, err := os.Readlink("/proc/self/exe")
	if err != nil {
		// Fallback if /proc/self/exe is not available (rare on Linux)
		selfExe = os.Args[0]
	}

	cmd := exec.CommandContext(ctx, selfExe)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Env = append(os.Environ(), envMarker+"=1")

	// Pass the read end of the pipe as fd 3
	cmd.ExtraFiles = []*os.File{r}

	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWUTS,
	}

	if s.Config.DisableNetwork {
		cmd.SysProcAttr.Cloneflags |= syscall.CLONE_NEWNET
	}

	// Start the process
	if err := cmd.Start(); err != nil {
		w.Close()
		return fmt.Errorf("failed to start command: %w", err)
	}

	// Add process to cgroup
	if err := s.Cgroup.AddProcess(cmd.Process.Pid); err != nil {
		w.Close()
		cmd.Process.Kill()
		return fmt.Errorf("failed to add process to cgroup: %w", err)
	}

	// Send configuration to child
	payload := childPayload{
		Config:  s.Config,
		Command: command,
		Args:    args,
	}
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		w.Close()
		cmd.Process.Kill()
		return fmt.Errorf("failed to send config to child: %w", err)
	}

	// Close write end to signal child
	w.Close()

	// Wait for completion
	return cmd.Wait()
}

// Cleanup removes the cgroup resources
func (s *Sandbox) Cleanup() error {
	return s.Cgroup.Cleanup()
}

// runChild is the entry point for the re-executed child process
func runChild() {
	// Read payload from fd 3
	f := os.NewFile(3, "pipe")
	var payload childPayload
	if err := json.NewDecoder(f).Decode(&payload); err != nil {
		fmt.Fprintf(os.Stderr, "child: failed to decode payload: %v\n", err)
		os.Exit(1)
	}
	f.Close()

	cfg := payload.Config

	// 1. Setup Mount Namespace
	// Make root private
	if err := syscall.Mount("", "/", "", syscall.MS_PRIVATE|syscall.MS_REC, ""); err != nil {
		panic(fmt.Sprintf("failed to make root private: %v", err))
	}

	// 2. Perform Mounts
	for _, m := range cfg.Mounts {
		target := m.Target
		if cfg.RootFS != "" {
			target = filepath.Join(cfg.RootFS, m.Target)
		}

		// Create target
		// We try to create it. If it exists, fine.
		// We need to know if it should be a dir or file.
		// We can check source.
		isDir := true
		if info, err := os.Stat(m.Source); err == nil && !info.IsDir() {
			isDir = false
		}

		if isDir {
			if err := os.MkdirAll(target, 0755); err != nil {
				// Ignore error if it exists?
			}
		} else {
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				// Ignore
			}
			// Create empty file if not exists
			if f, err := os.OpenFile(target, os.O_CREATE|os.O_RDONLY, 0644); err == nil {
				f.Close()
			}
		}

		// Bind mount
		if err := syscall.Mount(m.Source, target, "", syscall.MS_BIND, ""); err != nil {
			panic(fmt.Sprintf("failed to bind mount %s to %s: %v", m.Source, target, err))
		}

		// Remount RO if needed
		if m.ReadOnly {
			if err := syscall.Mount("", target, "", syscall.MS_BIND|syscall.MS_REMOUNT|syscall.MS_RDONLY, ""); err != nil {
				panic(fmt.Sprintf("failed to remount ro %s: %v", target, err))
			}
		}
	}

	// 3. Setup RootFS
	if cfg.RootFS != "" {
		// Mount proc
		procPath := filepath.Join(cfg.RootFS, "proc")
		if err := os.MkdirAll(procPath, 0755); err != nil {
			// ignore
		}
		if err := syscall.Mount("proc", procPath, "proc", 0, ""); err != nil {
			panic(fmt.Sprintf("failed to mount proc: %v", err))
		}

		// Chroot
		if err := syscall.Chroot(cfg.RootFS); err != nil {
			panic(fmt.Sprintf("failed to chroot to %s: %v", cfg.RootFS, err))
		}
		// Chdir to / after chroot
		if err := syscall.Chdir("/"); err != nil {
			panic(fmt.Sprintf("failed to chdir to /: %v", err))
		}
	} else {
		// Mount proc if not exists
		if _, err := os.Stat("/proc"); err == nil {
			if err := syscall.Mount("proc", "/proc", "proc", 0, ""); err != nil {
				// It might be already mounted, but we are in new PID ns, so we need new proc?
				// If we don't mount it, we see old proc?
				// In new PID ns, we usually need to mount proc to see correct PIDs.
				// But if we are not in RootFS, mounting over /proc might be tricky if it's busy.
				// Usually we mount to a new location or unmount old.
				// For simplicity, let's try mounting.
				// If it fails, maybe we don't care if we don't use ps.
			}
		}
	}

	// 4. WorkDir
	if cfg.WorkDir != "" {
		if err := os.MkdirAll(cfg.WorkDir, 0755); err != nil {
			// ignore
		}
		if err := syscall.Chdir(cfg.WorkDir); err != nil {
			panic(fmt.Sprintf("failed to chdir to %s: %v", cfg.WorkDir, err))
		}
	}

	// 5. Exec
	// LookPath?
	// If we are in chroot, LookPath uses chroot's PATH if we set it?
	// os.LookPath uses PATH env var.
	// We should use the Env passed in Config.

	// Set environment
	env := cfg.Env
	if len(env) == 0 {
		env = os.Environ()
	}

	// We need to find the executable.
	// If Command is absolute, use it.
	// If relative, look in PATH.
	// Note: os.LookPath looks in host filesystem if we haven't chrooted yet?
	// We HAVE chrooted. So os.LookPath checks inside chroot.
	// But we need to set PATH env var for LookPath to work correctly if it relies on os.Getenv("PATH").
	// os.LookPath reads PATH from os.Getenv.
	// We haven't set os.Setenv.

	// Let's set env vars in the process
	for _, e := range env {
		parts := strings.SplitN(e, "=", 2)
		if len(parts) == 2 {
			os.Setenv(parts[0], parts[1])
		}
	}

	// Drop privileges
	if cfg.Uid != 0 || cfg.Gid != 0 {
		// Drop supplementary groups
		if err := syscall.Setgroups([]int{}); err != nil {
			panic(fmt.Sprintf("failed to setgroups: %v", err))
		}
		if cfg.Gid != 0 {
			if err := syscall.Setgid(cfg.Gid); err != nil {
				panic(fmt.Sprintf("failed to setgid: %v", err))
			}
		}
		if cfg.Uid != 0 {
			if err := syscall.Setuid(cfg.Uid); err != nil {
				panic(fmt.Sprintf("failed to setuid: %v", err))
			}
		}
	}

	binary, err := exec.LookPath(payload.Command)
	if err != nil {
		panic(fmt.Sprintf("failed to find command %s: %v", payload.Command, err))
	}

	argv := append([]string{payload.Command}, payload.Args...)
	if err := syscall.Exec(binary, argv, env); err != nil {
		panic(fmt.Sprintf("failed to exec %s: %v", binary, err))
	}
}
