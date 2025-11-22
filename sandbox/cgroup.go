package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const cgroupMount = "/sys/fs/cgroup"

// Cgroup represents a Linux cgroup v2
type Cgroup struct {
	Path string
}

// NewCgroup creates a new cgroup with the given name
func NewCgroup(name string) (*Cgroup, error) {
	// Ensure name doesn't contain ".." or "/" to prevent traversal
	if strings.Contains(name, "..") || strings.Contains(name, "/") {
		return nil, fmt.Errorf("invalid cgroup name")
	}

	path := filepath.Join(cgroupMount, name)
	if err := os.MkdirAll(path, 0755); err != nil {
		return nil, fmt.Errorf("failed to create cgroup at %s: %w", path, err)
	}

	return &Cgroup{Path: path}, nil
}

// SetMemoryLimit sets the memory.max limit in bytes
func (c *Cgroup) SetMemoryLimit(bytes int64) error {
	return os.WriteFile(filepath.Join(c.Path, "memory.max"), []byte(strconv.FormatInt(bytes, 10)), 0644)
}

// SetCPULimit sets the cpu.max limit (quota and period in microseconds)
func (c *Cgroup) SetCPULimit(quota int64, period int64) error {
	// format: "$quota $period"
	if period == 0 {
		period = 100000 // 100ms default
	}
	val := fmt.Sprintf("%d %d", quota, period)
	return os.WriteFile(filepath.Join(c.Path, "cpu.max"), []byte(val), 0644)
}

// AddProcess adds a PID to the cgroup
func (c *Cgroup) AddProcess(pid int) error {
	return os.WriteFile(filepath.Join(c.Path, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0644)
}

// Cleanup removes the cgroup.
// It forcibly kills all processes in the cgroup and waits for them to exit before removing the directory.
func (c *Cgroup) Cleanup() error {
	// 1. Try to kill all processes
	if err := c.killAll(); err != nil {
		return fmt.Errorf("failed to kill processes: %w", err)
	}

	// 2. Wait for cgroup to be empty
	timeout := time.After(2 * time.Second)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-timeout:
			// Try one last kill
			c.killAll()
			return fmt.Errorf("timeout waiting for cgroup processes to exit")
		case <-ticker.C:
			empty, err := c.isEmpty()
			if err != nil {
				return fmt.Errorf("failed to check cgroup status: %w", err)
			}
			if empty {
				goto Remove
			}
			// Keep killing to handle stubborn processes or forks
			c.killAll()
		}
	}

Remove:
	// 3. Remove the directory
	// Retry a few times in case of filesystem delays
	var lastErr error
	for i := 0; i < 5; i++ {
		if err := os.Remove(c.Path); err == nil {
			return nil
		} else {
			lastErr = err
			if os.IsNotExist(err) {
				return nil
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("failed to remove cgroup at %s: %w", c.Path, lastErr)
}

func (c *Cgroup) killAll() error {
	// Try cgroup.kill feature (Linux 5.14+)
	killFile := filepath.Join(c.Path, "cgroup.kill")
	if err := os.WriteFile(killFile, []byte("1"), 0644); err == nil {
		return nil
	}

	// Fallback: Read cgroup.procs and kill individually
	procsFile := filepath.Join(c.Path, "cgroup.procs")
	data, err := os.ReadFile(procsFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	pids := strings.Fields(string(data))
	for _, pidStr := range pids {
		pid, _ := strconv.Atoi(pidStr)
		if pid <= 0 {
			continue
		}
		if proc, err := os.FindProcess(pid); err == nil {
			proc.Kill()
		}
	}
	return nil
}

func (c *Cgroup) isEmpty() (bool, error) {
	data, err := os.ReadFile(filepath.Join(c.Path, "cgroup.procs"))
	if err != nil {
		if os.IsNotExist(err) {
			return true, nil
		}
		return false, err
	}
	return len(strings.TrimSpace(string(data))) == 0, nil
}
