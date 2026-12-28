//  Copyright 2024 Google LLC
//
//  Licensed under the Apache License, Version 2.0 (the "License");
//  you may not use this file except in compliance with the License.
//  You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
//  Unless required by applicable law or agreed to in writing, software
//  distributed under the License is distributed on an "AS IS" BASIS,
//  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//  See the License for the specific language governing permissions and
//  limitations under the License.

//go:build linux

package iosched

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestNewModule(t *testing.T) {
	mod := NewModule(context.Background())
	if mod.ID != ioschedModuleID {
		t.Errorf("NewModule().ID = %q, want %q", mod.ID, ioschedModuleID)
	}
	if mod.BlockSetup == nil {
		t.Errorf("NewModule().BlockSetup = nil, want non-nil")
	}
}

func TestNoSysblock(t *testing.T) {
	tmpDir := t.TempDir()
	oldSysBlockPath := sysBlockPath
	sysBlockPath = filepath.Join(tmpDir, "sys", "block")

	t.Cleanup(func() {
		sysBlockPath = oldSysBlockPath
	})

	if err := moduleSetup(context.Background(), nil); err == nil {
		t.Fatal("moduleSetup() succeeded, want error")
	}
}

func TestIOSchedSuccess(t *testing.T) {
	tmpDir := t.TempDir()
	oldSysBlockPath := sysBlockPath
	sysBlockPath = filepath.Join(tmpDir, "sys", "block")

	t.Cleanup(func() {
		sysBlockPath = oldSysBlockPath
	})

	entries := []struct {
		devName string
		hasMq   bool
	}{
		{
			devName: "sda",
			hasMq:   true,
		},
		{
			devName: "sdb",
			hasMq:   false,
		},
	}

	prepareDir := func(devName string, hasMq bool) {
		if err := os.MkdirAll(filepath.Join(sysBlockPath, devName), 0755); err != nil {
			t.Fatalf("Failed to create dev directory: %v", err)
		}

		if !hasMq {
			return
		}

		if err := os.MkdirAll(filepath.Join(sysBlockPath, devName, "mq"), 0755); err != nil {
			t.Fatalf("Failed to create mq directory: %v", err)
		}

		queueDir := filepath.Join(sysBlockPath, devName, "queue")
		if err := os.MkdirAll(queueDir, 0755); err != nil {
			t.Fatalf("Failed to create queue directory: %v", err)
		}

		schedPath := filepath.Join(queueDir, "scheduler")
		f, err := os.Create(schedPath)
		if err != nil {
			t.Fatalf("Failed to create scheduler file: %v", err)
		}
		defer f.Close()
	}

	for _, tc := range entries {
		prepareDir(tc.devName, tc.hasMq)
	}

	if err := moduleSetup(context.Background(), nil); err != nil {
		t.Fatalf("Failed to setup module: %v", err)
	}
}

func prepareMQScheduler(t *testing.T, blockPath, devName, content string) string {
	t.Helper()
	queueDir := filepath.Join(blockPath, devName, "queue")
	if err := os.MkdirAll(queueDir, 0755); err != nil {
		t.Fatalf("os.MkdirAll(%q) failed: %v", queueDir, err)
	}
	mqDir := filepath.Join(blockPath, devName, "mq")
	if err := os.MkdirAll(mqDir, 0755); err != nil {
		t.Fatalf("os.MkdirAll(%q) failed: %v", mqDir, err)
	}
	schedPath := filepath.Join(queueDir, "scheduler")
	if err := os.WriteFile(schedPath, []byte(content), 0644); err != nil {
		t.Fatalf("os.WriteFile(%q) failed: %v", schedPath, err)
	}
	return schedPath
}

func TestSetupIOSchedulerSkipsDeviceErrors(t *testing.T) {
	tests := []struct {
		name      string
		deviceErr error
	}{
		{
			name:      "read_only_fs",
			deviceErr: &os.PathError{Op: "open", Path: "/sys/block/loop1/queue/scheduler", Err: syscall.EROFS},
		},
		{
			name:      "detached_device",
			deviceErr: &os.PathError{Op: "open", Path: "/sys/block/loop1/queue/scheduler", Err: syscall.ENOENT},
		},
		{
			name:      "permission_denied",
			deviceErr: &os.PathError{Op: "open", Path: "/sys/block/loop1/queue/scheduler", Err: syscall.EACCES},
		},
		{
			name:      "write_invalid_arg",
			deviceErr: &os.PathError{Op: "write", Path: "/sys/block/loop1/queue/scheduler", Err: syscall.EINVAL},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			blockPath := filepath.Join(t.TempDir(), "sys", "block")
			loopSchedPath := prepareMQScheduler(t, blockPath, "loop1", "mq-deadline")
			sdaSchedPath := prepareMQScheduler(t, blockPath, "sda", "mq-deadline")

			var sawError bool
			setScheduler := func(path string) error {
				if path == loopSchedPath {
					sawError = true
					return tc.deviceErr
				}
				return setDeviceScheduler(path)
			}

			if err := setupIOScheduler(blockPath, setScheduler); err != nil {
				t.Fatalf("setupIOScheduler(%q) = %v, want nil", blockPath, err)
			}
			if !sawError {
				t.Errorf("setScheduler called for %q = false, want true", loopSchedPath)
			}

			gotSDA, err := os.ReadFile(sdaSchedPath)
			if err != nil {
				t.Fatalf("os.ReadFile(%q) failed: %v", sdaSchedPath, err)
			}
			if string(gotSDA) != "none" {
				t.Errorf("os.ReadFile(%q) = %q, want %q", sdaSchedPath, string(gotSDA), "none")
			}

			gotLoop, err := os.ReadFile(loopSchedPath)
			if err != nil {
				t.Fatalf("os.ReadFile(%q) failed: %v", loopSchedPath, err)
			}
			if string(gotLoop) != "mq-deadline" {
				t.Errorf("os.ReadFile(%q) = %q, want %q", loopSchedPath, string(gotLoop), "mq-deadline")
			}
		})
	}
}

func TestModuleSetupSkipsUnwritableDevices(t *testing.T) {
	tmpDir := t.TempDir()
	oldSysBlockPath := sysBlockPath
	sysBlockPath = filepath.Join(tmpDir, "sys", "block")
	t.Cleanup(func() {
		sysBlockPath = oldSysBlockPath
	})

	// Device with mq directory but missing queue/scheduler (detached race).
	if err := os.MkdirAll(filepath.Join(sysBlockPath, "loop1", "mq"), 0755); err != nil {
		t.Fatalf("os.MkdirAll(loop1/mq) failed: %v", err)
	}
	// Device whose queue/scheduler path cannot be opened for writing (directory).
	if err := os.MkdirAll(filepath.Join(sysBlockPath, "loop2", "mq"), 0755); err != nil {
		t.Fatalf("os.MkdirAll(loop2/mq) failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(sysBlockPath, "loop2", "queue", "scheduler"), 0755); err != nil {
		t.Fatalf("os.MkdirAll(loop2/queue/scheduler) failed: %v", err)
	}
	sdaSchedPath := prepareMQScheduler(t, sysBlockPath, "sda", "mq-deadline")

	if err := moduleSetup(t.Context(), nil); err != nil {
		t.Fatalf("moduleSetup(ctx, nil) = %v, want nil", err)
	}

	gotSDA, err := os.ReadFile(sdaSchedPath)
	if err != nil {
		t.Fatalf("os.ReadFile(%q) failed: %v", sdaSchedPath, err)
	}
	if string(gotSDA) != "none" {
		t.Errorf("os.ReadFile(%q) = %q, want %q", sdaSchedPath, string(gotSDA), "none")
	}
}

func TestSetDeviceSchedulerMissingFile(t *testing.T) {
	missingPath := filepath.Join(t.TempDir(), "queue", "scheduler")
	err := setDeviceScheduler(missingPath)
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("setDeviceScheduler(%q) = %v, want error wrapping %v", missingPath, err, os.ErrNotExist)
	}
}
