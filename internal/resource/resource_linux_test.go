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
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

type constraintTestOpts struct {
	// overrideAll creates all the mock files.
	overrideAll bool
	// cgroupVersion dictates the cgroup version fs to mock.
	cgroupVersion int
	// hasCPUController indicates if the cpu controller is enabled.
	hasCPUController bool
	// hasMemoryController indicates if the memory controller is enabled.
	hasMemoryController bool
	// rootControllers overrides root cgroup.controllers content for cgroupv2 when non-empty.
	rootControllers string
}

func constraintTestSetup(t *testing.T, opts constraintTestOpts) (ConstraintClient, string) {
	t.Helper()
	tempDir := t.TempDir()
	testCgroupDir := filepath.Join(tempDir, "cgroup")
	if err := os.MkdirAll(testCgroupDir, 0755); err != nil {
		t.Fatalf("failed to create test cgroup directory: %v", err)
	}

	// Since the temp directory is in an actual file system, we need to use
	// os.RemoveAll to remove the cgroup directory.
	remove = os.RemoveAll
	t.Cleanup(func() {
		remove = syscall.Rmdir
	})

	if opts.cgroupVersion == 1 {
		// Create all the fake controllers -- cpu and memory.
		var cpuController, memoryController string
		if opts.hasCPUController || opts.overrideAll {
			cpuController = "cpu"
			if err := os.MkdirAll(filepath.Join(testCgroupDir, "cpu"), 0755); err != nil {
				t.Fatalf("failed to create cpu directory: %v", err)
			}
		}
		if opts.hasMemoryController || opts.overrideAll {
			memoryController = "memory"
			if err := os.MkdirAll(filepath.Join(testCgroupDir, "memory"), 0755); err != nil {
				t.Fatalf("failed to create memory directory: %v", err)
			}
		}
		return &cgroupv1Client{
			cgroupsDir:       testCgroupDir,
			memoryLimitFile:  "memory.limit_in_bytes",
			cpuController:    cpuController,
			memoryController: memoryController,
		}, testCgroupDir
	}
	// Make a fake cgroup.controllers file.
	controllers := make([]string, 0)
	if opts.hasCPUController || opts.overrideAll {
		controllers = append(controllers, "cpu")
	}
	if opts.hasMemoryController || opts.overrideAll {
		controllers = append(controllers, "memory")
	}
	rootControllers := opts.rootControllers
	if rootControllers == "" {
		rootControllers = "cpu memory"
	}
	if err := os.WriteFile(filepath.Join(testCgroupDir, "cgroup.controllers"), []byte(rootControllers), 0755); err != nil {
		t.Fatalf("failed to write cgroup.controllers file: %v", err)
	}

	// Write a cgroup.subtree_control file.
	if err := os.WriteFile(filepath.Join(testCgroupDir, "cgroup.subtree_control"), []byte(strings.Join(controllers, " ")), 0755); err != nil {
		t.Fatalf("failed to write cgroup.subtree_control file: %v", err)
	}
	return &cgroupv2Client{
		cgroupsDir:      testCgroupDir,
		memoryLimitFile: "memory.max",
	}, testCgroupDir
}

// TestInitCgroupv1 tests initializing the cgroupv1 client.
func TestInitCgroupv1(t *testing.T) {
	tests := []struct {
		name             string
		opts             constraintTestOpts
		cpuController    bool
		memoryController bool
	}{
		{
			name: "no-memory-or-cpu-controller",
			opts: constraintTestOpts{
				cgroupVersion: 1,
			},
		},
		{
			name: "no-memory-controller",
			opts: constraintTestOpts{
				cgroupVersion:    1,
				hasCPUController: true,
			},
			cpuController: true,
		},
		{
			name: "no-cpu-controller",
			opts: constraintTestOpts{
				cgroupVersion:       1,
				hasMemoryController: true,
			},
			memoryController: true,
		},
		{
			name: "both-controllers",
			opts: constraintTestOpts{
				cgroupVersion:       1,
				hasCPUController:    true,
				hasMemoryController: true,
			},
			cpuController:    true,
			memoryController: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, cgroupsDir := constraintTestSetup(t, test.opts)
			cv1Client, err := initCgroupv1(cgroupsDir)
			if err != nil {
				t.Fatalf("initCgroupv1() returned unexpected err %v, expected nil", err)
			}

			if test.cpuController != (cv1Client.cpuController != "") {
				t.Errorf("initCgroupv1() cpuController got %q, expected %v", cv1Client.cpuController, test.cpuController)
			}
			if test.memoryController != (cv1Client.memoryController != "") {
				t.Errorf("initCgroupv1() memoryController got %q, expected %v", cv1Client.memoryController, test.memoryController)
			}
		})
	}
}

// TestApplyResourceConstraintsV1 tests applying cgroup resource constraints when the kernel uses
// cgroupv1.
func TestApplyResourceConstraintsV1(t *testing.T) {
	tests := []struct {
		name         string
		opts         constraintTestOpts
		maxCPUUsage  int32
		wantCPU      bool
		wantCPUQuota string
		wantMemory   bool
	}{
		{
			name: "both_controllers",
			opts: constraintTestOpts{
				cgroupVersion:       1,
				hasCPUController:    true,
				hasMemoryController: true,
			},
			maxCPUUsage:  10,
			wantCPU:      true,
			wantCPUQuota: "10000",
			wantMemory:   true,
		},
		{
			name: "max_cpu_100",
			opts: constraintTestOpts{
				cgroupVersion:       1,
				hasCPUController:    true,
				hasMemoryController: true,
			},
			maxCPUUsage:  100,
			wantCPU:      true,
			wantCPUQuota: "100000",
			wantMemory:   true,
		},
		{
			name:        "missing_cpu_controller",
			opts:        constraintTestOpts{cgroupVersion: 1, hasMemoryController: true},
			maxCPUUsage: 10,
			wantMemory:  true,
		},
		{
			name:         "missing_memory_controller",
			opts:         constraintTestOpts{cgroupVersion: 1, hasCPUController: true},
			maxCPUUsage:  10,
			wantCPU:      true,
			wantCPUQuota: "10000",
		},
		{
			name:        "missing_both_controllers",
			opts:        constraintTestOpts{cgroupVersion: 1},
			maxCPUUsage: 10,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c, cgroupsDir := constraintTestSetup(t, test.opts)
			testName := "testPlugin_A"
			testConstraint := Constraint{PID: 1, Name: testName, MaxMemoryUsage: 50000, MaxCPUUsage: test.maxCPUUsage}

			if err := c.Apply(testConstraint); err != nil {
				t.Fatalf("Apply(%+v) = %v, want nil", testConstraint, err)
			}

			// Guard against writing directly under cgroupsDir when a controller name is empty.
			rootPluginDir := filepath.Join(cgroupsDir, testName)
			if _, err := os.Stat(rootPluginDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("os.Stat(%q) = %v, want os.ErrNotExist", rootPluginDir, err)
			}

			cpuDir := filepath.Join(cgroupsDir, "cpu", testName)
			if test.wantCPU {
				procsContents, err := os.ReadFile(filepath.Join(cpuDir, "cgroup.procs"))
				if err != nil {
					t.Fatalf("os.ReadFile(%q) = %v, want nil", filepath.Join(cpuDir, "cgroup.procs"), err)
				}
				if string(procsContents) != "1" {
					t.Errorf("cpu cgroup.procs = %q, want %q", string(procsContents), "1")
				}
				cpuPeriodContents, err := os.ReadFile(filepath.Join(cpuDir, "cpu.cfs_period_us"))
				if err != nil {
					t.Fatalf("os.ReadFile(%q) = %v, want nil", filepath.Join(cpuDir, "cpu.cfs_period_us"), err)
				}
				if string(cpuPeriodContents) != "100000" {
					t.Errorf("cpu.cfs_period_us = %q, want %q", string(cpuPeriodContents), "100000")
				}
				cpuQuotaContents, err := os.ReadFile(filepath.Join(cpuDir, "cpu.cfs_quota_us"))
				if err != nil {
					t.Fatalf("os.ReadFile(%q) = %v, want nil", filepath.Join(cpuDir, "cpu.cfs_quota_us"), err)
				}
				if string(cpuQuotaContents) != test.wantCPUQuota {
					t.Errorf("cpu.cfs_quota_us = %q, want %q", string(cpuQuotaContents), test.wantCPUQuota)
				}
			} else if _, err := os.Stat(cpuDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("os.Stat(%q) = %v, want os.ErrNotExist", cpuDir, err)
			}

			memDir := filepath.Join(cgroupsDir, "memory", testName)
			if test.wantMemory {
				procsContents, err := os.ReadFile(filepath.Join(memDir, "cgroup.procs"))
				if err != nil {
					t.Fatalf("os.ReadFile(%q) = %v, want nil", filepath.Join(memDir, "cgroup.procs"), err)
				}
				if string(procsContents) != "1" {
					t.Errorf("memory cgroup.procs = %q, want %q", string(procsContents), "1")
				}
				memoryContents, err := os.ReadFile(filepath.Join(memDir, "memory.limit_in_bytes"))
				if err != nil {
					t.Fatalf("os.ReadFile(%q) = %v, want nil", filepath.Join(memDir, "memory.limit_in_bytes"), err)
				}
				if string(memoryContents) != "50000" {
					t.Errorf("memory.limit_in_bytes = %q, want %q", string(memoryContents), "50000")
				}
			} else if _, err := os.Stat(memDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("os.Stat(%q) = %v, want os.ErrNotExist", memDir, err)
			}
		})
	}
}

func TestApplyResourceConstraintsV1InvalidCPU(t *testing.T) {
	tests := []struct {
		name string
		opts constraintTestOpts
	}{
		{
			name: "cpu_controller_enabled",
			opts: constraintTestOpts{cgroupVersion: 1, hasCPUController: true, hasMemoryController: true},
		},
		{
			name: "cpu_controller_disabled",
			opts: constraintTestOpts{cgroupVersion: 1, hasMemoryController: true},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c, cgroupsDir := constraintTestSetup(t, test.opts)
			constraint := Constraint{PID: 1, Name: "testPlugin_Invalid", MaxMemoryUsage: 50000, MaxCPUUsage: 101}

			if err := c.Apply(constraint); err == nil { // if NO error
				t.Fatalf("Apply(%+v) = nil, want non-nil error", constraint)
			}
			for _, dir := range []string{
				filepath.Join(cgroupsDir, "cpu", constraint.Name),
				filepath.Join(cgroupsDir, "memory", constraint.Name),
			} {
				if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("os.Stat(%q) = %v, want os.ErrNotExist", dir, err)
				}
			}
		})
	}
}

func TestApplyResourceConstraintsV2(t *testing.T) {
	tests := []struct {
		name               string
		opts               constraintTestOpts
		constraint         Constraint
		wantCgroup         bool
		wantCPU            bool
		wantCPUMax         string
		wantMemory         bool
		wantSubtreeControl string
	}{
		{
			name: "both_controllers",
			opts: constraintTestOpts{
				cgroupVersion:       2,
				hasCPUController:    true,
				hasMemoryController: true,
			},
			constraint:         Constraint{PID: 1, Name: "testPlugin_B", MaxMemoryUsage: 50000, MaxCPUUsage: 10},
			wantCgroup:         true,
			wantCPU:            true,
			wantCPUMax:         "10000 100000",
			wantMemory:         true,
			wantSubtreeControl: "+cpu +memory",
		},
		{
			name: "max_cpu_100",
			opts: constraintTestOpts{
				cgroupVersion:       2,
				hasCPUController:    true,
				hasMemoryController: true,
			},
			constraint:         Constraint{PID: 1, Name: "testPlugin_B", MaxMemoryUsage: 50000, MaxCPUUsage: 100},
			wantCgroup:         true,
			wantCPU:            true,
			wantCPUMax:         "100000 100000",
			wantMemory:         true,
			wantSubtreeControl: "+cpu +memory",
		},
		{
			name:               "cpu_not_delegated_in_root_subtree_control",
			opts:               constraintTestOpts{cgroupVersion: 2, hasMemoryController: true},
			constraint:         Constraint{PID: 1, Name: "testPlugin_B", MaxMemoryUsage: 50000, MaxCPUUsage: 10},
			wantCgroup:         true,
			wantMemory:         true,
			wantSubtreeControl: "+memory",
		},
		{
			name:               "memory_not_delegated_in_root_subtree_control",
			opts:               constraintTestOpts{cgroupVersion: 2, hasCPUController: true},
			constraint:         Constraint{PID: 1, Name: "testPlugin_B", MaxMemoryUsage: 50000, MaxCPUUsage: 10},
			wantCgroup:         true,
			wantCPU:            true,
			wantCPUMax:         "10000 100000",
			wantSubtreeControl: "+cpu",
		},
		{
			name:               "memory_disabled_in_root_controllers",
			opts:               constraintTestOpts{cgroupVersion: 2, hasCPUController: true, hasMemoryController: true, rootControllers: "cpu"},
			constraint:         Constraint{PID: 1, Name: "testPlugin_B", MaxMemoryUsage: 50000, MaxCPUUsage: 10},
			wantCgroup:         true,
			wantCPU:            true,
			wantCPUMax:         "10000 100000",
			wantSubtreeControl: "+cpu",
		},
		{
			name:       "missing_both_controllers",
			opts:       constraintTestOpts{cgroupVersion: 2},
			constraint: Constraint{PID: 1, Name: "testPlugin_B", MaxMemoryUsage: 50000, MaxCPUUsage: 10},
		},
		{
			name:       "memory_constraint_with_memory_controller_disabled",
			opts:       constraintTestOpts{cgroupVersion: 2, hasCPUController: true},
			constraint: Constraint{PID: 1, Name: "testPlugin_B", MaxMemoryUsage: 50000},
		},
		{
			name:       "zero_constraints",
			opts:       constraintTestOpts{cgroupVersion: 2, hasCPUController: true, hasMemoryController: true},
			constraint: Constraint{PID: 1, Name: "testPlugin_B"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c, cgroupsDir := constraintTestSetup(t, test.opts)
			rootSubtreePath := filepath.Join(cgroupsDir, "cgroup.subtree_control")
			wantRootSubtree, err := os.ReadFile(rootSubtreePath)
			if err != nil {
				t.Fatalf("initial os.ReadFile(%q) = %v, want nil", rootSubtreePath, err)
			}

			if err := c.Apply(test.constraint); err != nil {
				t.Fatalf("Apply(%+v) = %v, want nil", test.constraint, err)
			}

			gotRootSubtree, err := os.ReadFile(rootSubtreePath)
			if err != nil {
				t.Fatalf("post-Apply os.ReadFile(%q) = %v, want nil", rootSubtreePath, err)
			}
			if string(gotRootSubtree) != string(wantRootSubtree) {
				t.Errorf("root cgroup.subtree_control = %q, want unchanged %q", string(gotRootSubtree), string(wantRootSubtree))
			}

			guestAgentDir := filepath.Join(cgroupsDir, guestAgentCgroupDir)
			pluginDir := filepath.Join(guestAgentDir, test.constraint.Name)
			if !test.wantCgroup {
				if _, err := os.Stat(guestAgentDir); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("os.Stat(%q) = %v, want os.ErrNotExist", guestAgentDir, err)
				}
				return
			}

			subtreeContents, err := os.ReadFile(filepath.Join(guestAgentDir, "cgroup.subtree_control"))
			if err != nil {
				t.Fatalf("os.ReadFile(%q) = %v, want nil", filepath.Join(guestAgentDir, "cgroup.subtree_control"), err)
			}
			if string(subtreeContents) != test.wantSubtreeControl {
				t.Errorf("guest_agent cgroup.subtree_control = %q, want %q", string(subtreeContents), test.wantSubtreeControl)
			}

			procsContents, err := os.ReadFile(filepath.Join(pluginDir, "cgroup.procs"))
			if err != nil {
				t.Fatalf("os.ReadFile(%q) = %v, want nil", filepath.Join(pluginDir, "cgroup.procs"), err)
			}
			if string(procsContents) != "1" {
				t.Errorf("cgroup.procs = %q, want %q", string(procsContents), "1")
			}

			memFile := filepath.Join(pluginDir, "memory.max")
			if test.wantMemory {
				memoryContents, err := os.ReadFile(memFile)
				if err != nil {
					t.Fatalf("os.ReadFile(%q) = %v, want nil", memFile, err)
				}
				if string(memoryContents) != "50000" {
					t.Errorf("memory.max = %q, want %q", string(memoryContents), "50000")
				}
			} else if _, err := os.Stat(memFile); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("os.Stat(%q) = %v, want os.ErrNotExist", memFile, err)
			}

			cpuFile := filepath.Join(pluginDir, "cpu.max")
			if test.wantCPU {
				cpuMaxContents, err := os.ReadFile(cpuFile)
				if err != nil {
					t.Fatalf("os.ReadFile(%q) = %v, want nil", cpuFile, err)
				}
				if string(cpuMaxContents) != test.wantCPUMax {
					t.Errorf("cpu.max = %q, want %q", string(cpuMaxContents), test.wantCPUMax)
				}
			} else if _, err := os.Stat(cpuFile); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("os.Stat(%q) = %v, want os.ErrNotExist", cpuFile, err)
			}
		})
	}
}

func TestApplyResourceConstraintsV2ExistingSubtreeControl(t *testing.T) {
	tests := []struct {
		name               string
		existingSubtree    string
		wantSubtreeControl string
	}{
		{
			name:               "adds_missing_controller",
			existingSubtree:    "memory",
			wantSubtreeControl: "+cpu +memory",
		},
		{
			name:               "keeps_already_delegated_controllers",
			existingSubtree:    "cpu memory",
			wantSubtreeControl: "cpu memory",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c, cgroupsDir := constraintTestSetup(t, constraintTestOpts{cgroupVersion: 2, hasCPUController: true, hasMemoryController: true})
			guestAgentDir := filepath.Join(cgroupsDir, guestAgentCgroupDir)
			if err := os.MkdirAll(guestAgentDir, 0755); err != nil {
				t.Fatalf("os.MkdirAll(%q) = %v, want nil", guestAgentDir, err)
			}
			subtreeFile := filepath.Join(guestAgentDir, "cgroup.subtree_control")
			if err := os.WriteFile(subtreeFile, []byte(test.existingSubtree), 0755); err != nil {
				t.Fatalf("os.WriteFile(%q) = %v, want nil", subtreeFile, err)
			}

			constraint := Constraint{PID: 1, Name: "testPlugin_Update", MaxMemoryUsage: 50000, MaxCPUUsage: 10}
			if err := c.Apply(constraint); err != nil {
				t.Fatalf("Apply(%+v) = %v, want nil", constraint, err)
			}

			got, err := os.ReadFile(subtreeFile)
			if err != nil {
				t.Fatalf("os.ReadFile(%q) = %v, want nil", subtreeFile, err)
			}
			if string(got) != test.wantSubtreeControl {
				t.Errorf("guest_agent cgroup.subtree_control = %q, want %q", string(got), test.wantSubtreeControl)
			}
		})
	}
}

func TestApplyResourceConstraintsV2InvalidCPU(t *testing.T) {
	tests := []struct {
		name string
		opts constraintTestOpts
	}{
		{
			name: "cpu_controller_enabled",
			opts: constraintTestOpts{cgroupVersion: 2, hasCPUController: true, hasMemoryController: true},
		},
		{
			name: "cpu_controller_disabled",
			opts: constraintTestOpts{cgroupVersion: 2, hasMemoryController: true},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c, cgroupsDir := constraintTestSetup(t, test.opts)
			constraint := Constraint{PID: 1, Name: "testPlugin_Invalid", MaxMemoryUsage: 50000, MaxCPUUsage: 101}

			if err := c.Apply(constraint); err == nil { // if NO error
				t.Fatalf("Apply(%+v) = nil, want non-nil error", constraint)
			}
			guestAgentDir := filepath.Join(cgroupsDir, guestAgentCgroupDir)
			if _, err := os.Stat(guestAgentDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("os.Stat(%q) = %v, want os.ErrNotExist", guestAgentDir, err)
			}
		})
	}
}

func TestRemoveConstraintV1MissingController(t *testing.T) {
	c, cgroupsDir := constraintTestSetup(t, constraintTestOpts{cgroupVersion: 1, hasMemoryController: true})
	unrelatedDir := filepath.Join(cgroupsDir, "testPlugin_A")
	if err := os.MkdirAll(unrelatedDir, 0755); err != nil {
		t.Fatalf("os.MkdirAll(%q) = %v, want nil", unrelatedDir, err)
	}
	constraint := Constraint{PID: 1, Name: "testPlugin_A", MaxMemoryUsage: 50000, MaxCPUUsage: 10}
	if err := c.Apply(constraint); err != nil {
		t.Fatalf("Apply(%+v) = %v, want nil", constraint, err)
	}

	if err := c.RemoveConstraint(t.Context(), constraint.Name); err != nil {
		t.Fatalf("RemoveConstraint(%q) = %v, want nil", constraint.Name, err)
	}
	memDir := filepath.Join(cgroupsDir, "memory", constraint.Name)
	if _, err := os.Stat(memDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("os.Stat(%q) = %v, want os.ErrNotExist", memDir, err)
	}
	if _, err := os.Stat(unrelatedDir); err != nil {
		t.Errorf("unrelated root dir os.Stat(%q) = %v, want nil", unrelatedDir, err)
	}
}

func TestRemoveConstraintV1(t *testing.T) {
	opts := constraintTestOpts{cgroupVersion: 1, hasCPUController: true, hasMemoryController: true}
	c, cgroupsDir := constraintTestSetup(t, opts)
	testName := "testPlugin_A"
	testConstraint := Constraint{1, testName, 50000, 10}

	// No error should occur.
	if err := c.Apply(testConstraint); err != nil {
		t.Fatalf("Apply(ctx, %+v) returned unexpected err %v, expected nil", testConstraint, err)
	}

	if err := c.RemoveConstraint(context.Background(), testName); err != nil {
		t.Fatalf("RemoveConstraint(ctx, %s) returned unexpected err %v, expected nil", testName, err)
	}

	// Check the group doesn't exist in cpu controller.
	files, err := os.ReadDir(filepath.Join(cgroupsDir, "cpu"))
	if err != nil {
		t.Fatalf("failed to read cpu directory: %v", err)
	}

	for _, file := range files {
		if !file.IsDir() {
			continue
		}
		if file.Name() == testName {
			t.Fatalf("plugin cgroup %q for cpu still exists", file.Name())
		}
	}

	// Check the group doesn't exist in memory controller.
	files, err = os.ReadDir(filepath.Join(cgroupsDir, "memory"))
	if err != nil {
		t.Fatalf("failed to read memory directory: %v", err)
	}
	for _, file := range files {
		if !file.IsDir() {
			continue
		}
		if file.Name() == testName {
			t.Fatalf("plugin cgroup %q for memory still exists", file.Name())
		}
	}
}

func TestRemoveConstraintV2(t *testing.T) {
	opts := constraintTestOpts{cgroupVersion: 2, hasCPUController: true, hasMemoryController: true}
	c, cgroupsDir := constraintTestSetup(t, opts)
	testName := "testPlugin_A"
	testConstraint := Constraint{1, testName, 50000, 10}

	// No error should occur.
	if err := c.Apply(testConstraint); err != nil {
		t.Fatalf("Apply(ctx, %+v) returned unexpected err %v, expected nil", testConstraint, err)
	}

	if err := c.RemoveConstraint(context.Background(), testName); err != nil {
		t.Fatalf("RemoveConstraint(ctx, %s) returned unexpected err %v, expected nil", testName, err)
	}

	// Check the group doesn't exist in guest agent cgroup.
	files, err := os.ReadDir(filepath.Join(cgroupsDir, guestAgentCgroupDir))
	if err != nil {
		t.Fatalf("failed to read cgroup directory for guest agent: %v", err)
	}
	for _, file := range files {
		if !file.IsDir() {
			continue
		}
		if file.Name() == testName {
			t.Fatalf("plugin cgroup %q for guest agent still exists", file.Name())
		}
	}
}
