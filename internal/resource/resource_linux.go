//  Copyright 2024 Google LLC
//
//  Licensed under the Apache License, Version 2.0 (the "License");
//  you may not use this file except in compliance with the License.
//  You may obtain a copy of the License at
//
//     https://www.apache.org/licenses/LICENSE-2.0
//
//  Unless required by applicable law or agreed to in writing, software
//  distributed under the License is distributed on an "AS IS" BASIS,
//  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//  See the License for the specific language governing permissions and
//  limitations under the License.

//go:build linux

package resource

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/GoogleCloudPlatform/galog"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/retry"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/utils/file"
)

// cgroupv1Client is the default client for cgroupv1.
type cgroupv1Client struct {
	oomV1Watcher
	cgroupsDir       string
	memoryLimitFile  string
	cpuController    string
	memoryController string
}

// cgroupv2Client is the default client for cgroupv2.
type cgroupv2Client struct {
	oomV2Watcher
	cgroupsDir      string
	memoryLimitFile string
}

// cgroupVersion is the cgroup version. Because there are differences in file
// directory setups between the two versions, different implementations for each
// of the versions are required.
type cgroupVersion int

const (
	// cgroupv1 is cgroup version.
	cgroupv1 cgroupVersion = iota + 1
	cgroupv2

	// defaultCgroupsDir is the default directory for cgroups.
	defaultCgroupsDir = "/sys/fs/cgroup"

	// guestAgentCgroupDir is the default directory for the guest agent's cgroup.
	guestAgentCgroupDir = "guest_agent"

	// maxCycles is the maximum number of cycles for CPU periods. This is the
	// default used by cgroups.
	maxCycles = 100000
)

var (
	// remove is the function to remove a cgroup directory. This is stubbed out for testing.
	remove = syscall.Rmdir
)

func init() {
	// Check if the cgroup is v1 or v2. This is most easily done by checking the
	// existence of the cgroup.controllers file in the base cgroups directory.
	if file.Exists(filepath.Join(defaultCgroupsDir, "cgroup.controllers"), file.TypeFile) {
		Client = &cgroupv2Client{
			cgroupsDir:      defaultCgroupsDir,
			memoryLimitFile: "memory.max",
		}
	} else {
		c, err := initCgroupv1(defaultCgroupsDir)
		if err != nil {
			galog.Errorf("Error initializing cgroupv1: %v", err)
		}
		Client = c
	}
}

func initCgroupv1(cgroupsDir string) (*cgroupv1Client, error) {
	var memoryController, cpuController string
	files, err := os.ReadDir(cgroupsDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read cgroup directory: %w", err)
	}
	for _, file := range files {
		if !file.IsDir() {
			continue
		}

		// Some controllers are mounted together, with their names separated by commas.
		nameSplit := strings.Split(file.Name(), ",")
		for _, ctrl := range nameSplit {
			if ctrl == "cpu" {
				// Found the cpu controller.
				cpuController = file.Name()
			}
			if ctrl == "memory" {
				// Found the memory controller.
				memoryController = file.Name()
			}
		}
	}
	return &cgroupv1Client{
		cgroupsDir:       cgroupsDir,
		memoryLimitFile:  "memory.limit_in_bytes",
		cpuController:    cpuController,
		memoryController: memoryController,
	}, nil
}

func writeCgroupProcs(controllerDir string, pid int) error {
	procsFile := filepath.Join(controllerDir, "cgroup.procs")
	if err := os.WriteFile(procsFile, []byte(strconv.Itoa(pid)), 0755); err != nil {
		return fmt.Errorf("writing cgroup.procs: %w", err)
	}
	return nil
}

func writeCPUControllerConfig(controllerDir string, constraint Constraint, version cgroupVersion) error {
	if constraint.MaxCPUUsage > 100 {
		return fmt.Errorf("MaxCPUUsage must be <= 100, got %d", constraint.MaxCPUUsage)
	}

	// Write file to constrain CPU usage.
	// The values in the file are the number of cycles allowed per maximum number
	// of cycles, both configurable by the user.
	cpuCycles := int(constraint.MaxCPUUsage) * maxCycles / 100
	switch version {
	case cgroupv1:
		if err := os.WriteFile(filepath.Join(controllerDir, "cpu.cfs_quota_us"), []byte(strconv.Itoa(cpuCycles)), 0755); err != nil {
			return fmt.Errorf("writing cpu.cfs_quota_us: %w", err)
		}
		if err := os.WriteFile(filepath.Join(controllerDir, "cpu.cfs_period_us"), []byte(strconv.Itoa(maxCycles)), 0755); err != nil {
			return fmt.Errorf("writing cpu.cfs_period_us: %w", err)
		}
	case cgroupv2:
		fileContents := fmt.Sprintf("%d %d", cpuCycles, maxCycles)
		if err := os.WriteFile(filepath.Join(controllerDir, "cpu.max"), []byte(fileContents), 0755); err != nil {
			return fmt.Errorf("writing cpu.max: %w", err)
		}
	}

	return nil
}

func writeMemoryControllerConfig(controllerDir string, constraint Constraint, memoryLimitFile string) error {
	// Write a file to limit memory usage.
	memoryFile := filepath.Join(controllerDir, memoryLimitFile)
	if err := os.WriteFile(memoryFile, []byte(strconv.Itoa(int(constraint.MaxMemoryUsage))), 0755); err != nil {
		return fmt.Errorf("failed to write to %s: %w", memoryLimitFile, err)
	}
	return nil
}

// Apply applies resource constraints to the process with the given PID using
// cgroupv1.
func (c cgroupv1Client) Apply(constraint Constraint) error {
	if constraint.MaxCPUUsage > 100 {
		return fmt.Errorf("MaxCPUUsage must be <= 100, got %d", constraint.MaxCPUUsage)
	}
	if constraint.MaxCPUUsage != 0 {
		if err := c.applyCPU(constraint); err != nil {
			return err
		}
	}
	if constraint.MaxMemoryUsage != 0 {
		if err := c.applyMemory(constraint); err != nil {
			return err
		}
	}
	return nil
}

func (c cgroupv1Client) applyCPU(constraint Constraint) error {
	if c.cpuController == "" {
		galog.Warnf("Cgroup CPU controller is disabled, skipping CPU constraint for %q", constraint.Name)
		return nil
	}
	cpuControllerDir := filepath.Join(c.cgroupsDir, c.cpuController, constraint.Name)
	if err := os.MkdirAll(cpuControllerDir, 0755); err != nil {
		return fmt.Errorf("creating cgroup cpu controller directory: %w", err)
	}
	if err := writeCPUControllerConfig(cpuControllerDir, constraint, cgroupv1); err != nil {
		return err
	}
	return writeCgroupProcs(cpuControllerDir, constraint.PID)
}

func (c cgroupv1Client) applyMemory(constraint Constraint) error {
	if c.memoryController == "" {
		galog.Warnf("Cgroup memory controller is disabled, skipping memory constraint for %q", constraint.Name)
		return nil
	}
	memoryControllerDir := filepath.Join(c.cgroupsDir, c.memoryController, constraint.Name)
	if err := os.MkdirAll(memoryControllerDir, 0755); err != nil {
		return fmt.Errorf("creating cgroup memory controller directory: %w", err)
	}
	if err := writeMemoryControllerConfig(memoryControllerDir, constraint, c.memoryLimitFile); err != nil {
		return err
	}
	return writeCgroupProcs(memoryControllerDir, constraint.PID)
}

// RemoveConstraint removes resource constraints from the process with the given
// name using cgroupv1.
func (c cgroupv1Client) RemoveConstraint(ctx context.Context, name string) error {
	var errs []error
	if c.cpuController != "" {
		if err := removeCgroup(ctx, filepath.Join(c.cgroupsDir, c.cpuController, name)); err != nil {
			errs = append(errs, err)
		}
	}
	if c.memoryController != "" {
		if err := removeCgroup(ctx, filepath.Join(c.cgroupsDir, c.memoryController, name)); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// cgroupControllers records which cgroupv2 controllers are present or needed.
type cgroupControllers struct {
	cpu    bool
	memory bool
}

// readEnabledControllers reads a cgroupv2 controller list file such as
// cgroup.controllers or cgroup.subtree_control.
func readEnabledControllers(path string) (cgroupControllers, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return cgroupControllers{}, err
	}
	fields := strings.Fields(string(contents))
	return cgroupControllers{
		cpu:    slices.Contains(fields, "cpu"),
		memory: slices.Contains(fields, "memory"),
	}, nil
}

// ensureSubtreeControl enables the available controllers in a child cgroup's
// cgroup.subtree_control file when any needed controller is not yet delegated.
func ensureSubtreeControl(path string, enabled, needed cgroupControllers) error {
	cur, err := readEnabledControllers(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("reading subtree_control: %w", err)
	}
	if (!needed.cpu || cur.cpu) && (!needed.memory || cur.memory) {
		return nil
	}

	var controllers []string
	if enabled.cpu {
		controllers = append(controllers, "+cpu")
	}
	if enabled.memory {
		controllers = append(controllers, "+memory")
	}
	if err := os.WriteFile(path, []byte(strings.Join(controllers, " ")), 0755); err != nil {
		return fmt.Errorf("writing subtree_control: %w", err)
	}
	return nil
}

func controllerSkipReason(available bool) string {
	if !available {
		return "disabled in root cgroup.controllers"
	}
	return "not delegated in root cgroup.subtree_control"
}

// Apply applies resource constraints to the process with the given PID using
// cgroupv2.
func (c cgroupv2Client) Apply(constraint Constraint) error {
	if constraint.MaxCPUUsage > 100 {
		return fmt.Errorf("MaxCPUUsage must be <= 100, got %d", constraint.MaxCPUUsage)
	}
	if constraint.MaxCPUUsage == 0 && constraint.MaxMemoryUsage == 0 {
		return nil
	}

	// Check which controllers are available and delegated by the root cgroup.
	avail, err := readEnabledControllers(filepath.Join(c.cgroupsDir, "cgroup.controllers"))
	if err != nil {
		return fmt.Errorf("reading cgroup.controllers: %w", err)
	}
	sub, err := readEnabledControllers(filepath.Join(c.cgroupsDir, "cgroup.subtree_control"))
	if err != nil {
		return fmt.Errorf("reading cgroup.subtree_control: %w", err)
	}
	enabled := cgroupControllers{
		cpu:    avail.cpu && sub.cpu,
		memory: avail.memory && sub.memory,
	}

	needed := cgroupControllers{
		cpu:    constraint.MaxCPUUsage != 0,
		memory: constraint.MaxMemoryUsage != 0,
	}
	if needed.cpu && !enabled.cpu {
		galog.Warnf("Cgroup CPU controller is %s, skipping CPU constraint for %q", controllerSkipReason(avail.cpu), constraint.Name)
		needed.cpu = false
	}
	if needed.memory && !enabled.memory {
		galog.Warnf("Cgroup memory controller is %s, skipping memory constraint for %q", controllerSkipReason(avail.memory), constraint.Name)
		needed.memory = false
	}
	if !needed.cpu && !needed.memory {
		return nil
	}

	guestAgentDir := filepath.Join(c.cgroupsDir, guestAgentCgroupDir)
	if err := os.MkdirAll(guestAgentDir, 0755); err != nil {
		return fmt.Errorf("creating guest_agent cgroup: %w", err)
	}
	if err := ensureSubtreeControl(filepath.Join(guestAgentDir, "cgroup.subtree_control"), enabled, needed); err != nil {
		return err
	}

	pluginPath := filepath.Join(guestAgentDir, constraint.Name)
	if err := os.MkdirAll(pluginPath, 0755); err != nil {
		return fmt.Errorf("creating cgroup directory for %s: %w", constraint.Name, err)
	}
	if needed.cpu {
		if err := writeCPUControllerConfig(pluginPath, constraint, cgroupv2); err != nil {
			return err
		}
	}
	if needed.memory {
		if err := writeMemoryControllerConfig(pluginPath, constraint, c.memoryLimitFile); err != nil {
			return err
		}
	}
	return writeCgroupProcs(pluginPath, constraint.PID)
}

// RemoveConstraint removes a resource constraint from the process with the
// given name using cgroupv2.
func (c cgroupv2Client) RemoveConstraint(ctx context.Context, name string) error {
	return removeCgroup(ctx, filepath.Join(c.cgroupsDir, guestAgentCgroupDir, name))
}

// removeCgroup function is responsible for managing the deletion of cgroup
// directories. It tries to handle EBUSY errors encountered during the removal
// process by implementing a retry mechanism with exponential backoff. These
// errors usually occur when the cgroup is still in use. For example, it may
// happen when trying to delete a cgroup directory associated with a recently
// terminated or stopped process.
func removeCgroup(ctx context.Context, dir string) error {
	galog.Debugf("Removing cgroup directory %q", dir)

	policy := retry.Policy{MaxAttempts: 5, Jitter: time.Millisecond * 100, BackoffFactor: 2}
	return retry.Run(ctx, policy, func() error {
		// NOENT is ignored in case the directory was already removed or never existed.
		if err := remove(dir); err != nil && !errors.Is(err, syscall.ENOENT) {
			return fmt.Errorf("unable to remove cgroup directory %q: %w", dir, err)
		}
		return nil
	})
}
