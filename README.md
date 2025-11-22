# Go Sandbox Library

This library provides a way to run untrusted code in an isolated environment using Linux Cgroups v2 and Namespaces.

## Features

*   **Resource Limits**: Memory and CPU limits using Cgroups v2.
*   **Isolation**: Network, PID, IPC, UTS, and Mount namespaces.
*   **Filesystem Isolation**: Support for `chroot` (RootFS) and bind mounts.
*   **Environment Variables**: Custom environment variables for the sandboxed process.
*   **Time Limit**: Execution timeout enforcement.
*   **Multiple Commands**: You can run multiple commands sequentially in the same resource context (Sandbox).

## Prerequisites

*   **Linux Kernel**: 5.8+ recommended for full Cgroup v2 support.
*   **Root Privileges**: Required to create cgroups and namespaces.
*   **Cgroup v2 Mount**: `/sys/fs/cgroup` must be mounted as cgroup2.

## Usage

```go
package main

import (
    "os"
    "time"
    "example/sandbox"
)

func main() {
    // Define mounts
    mounts := []sandbox.Mount{
        {Source: "/bin", Target: "/bin", ReadOnly: true},
        {Source: "/lib", Target: "/lib", ReadOnly: true},
        {Source: "/usr", Target: "/usr", ReadOnly: true},
        {Source: "/path/to/code", Target: "/app", ReadOnly: false},
    }

    cfg := sandbox.Config{
        Name:           "my-sandbox",
        MemoryLimit:    100 * 1024 * 1024, // 100 MB
        CPUQuota:       10000,             // 10% CPU
        DisableNetwork: true,
        TimeLimit:      5 * time.Second,
        RootFS:         "/tmp/rootfs",     // Optional: Path to rootfs
        WorkDir:        "/app",            // Working directory inside sandbox
        Mounts:         mounts,
        Env:            []string{"PATH=/bin:/usr/bin"},
    }

    sb, err := sandbox.New(cfg)
    if err != nil {
        panic(err)
    }
    defer sb.Cleanup()

    // Run build
    sb.Run(os.Stdout, os.Stderr, "go", "build", "-o", "app", "./main.go")

    // Run app
    sb.Run(os.Stdout, os.Stderr, "./app")
}
```

## Configuration

*   `Name`: Name of the sandbox (used for cgroup name).
*   `MemoryLimit`: Memory limit in bytes.
*   `CPUQuota`: CPU quota in microseconds.
*   `CPUPeriod`: CPU period in microseconds.
*   `DisableNetwork`: If true, creates a new network namespace (no network access).
*   `TimeLimit`: Execution time limit.
*   `RootFS`: Path to the directory to be used as the root filesystem (`chroot`). If empty, uses host root (but still isolates mounts).
*   `WorkDir`: Working directory inside the sandbox.
*   `Mounts`: List of bind mounts (`Source`, `Target`, `ReadOnly`).
*   `Env`: List of environment variables (`KEY=VALUE`).
