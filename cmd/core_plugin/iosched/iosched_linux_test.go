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

func TestIOSchedSkipsReadOnlyDevice(t *testing.T) {
	tmpDir := t.TempDir()
	oldSysBlockPath := sysBlockPath
	oldOpenFile := openFile
	sysBlockPath = filepath.Join(tmpDir, "sys", "block")
	t.Cleanup(func() {
		sysBlockPath = oldSysBlockPath
		openFile = oldOpenFile
	})

	loopSchedPath := prepareMQScheduler(t, sysBlockPath, "loop1", "mq-deadline")
	sdaSchedPath := prepareMQScheduler(t, sysBlockPath, "sda", "mq-deadline")

	var sawReadOnly bool
	openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		if name == loopSchedPath {
			sawReadOnly = true
			return nil, &os.PathError{Op: "open", Path: name, Err: syscall.EROFS}
		}
		return os.OpenFile(name, flag, perm)
	}

	if err := moduleSetup(t.Context(), nil); err != nil {
		t.Fatalf("moduleSetup(ctx, nil) = %v, want nil", err)
	}
	if !sawReadOnly {
		t.Errorf("openFile called for %q = false, want true", loopSchedPath)
	}

	gotSDA, err := os.ReadFile(sdaSchedPath)
	if err != nil {
		t.Fatalf("os.ReadFile(%q) failed: %v", sdaSchedPath, err)
	}
	if string(gotSDA) != "none" {
		t.Errorf("scheduler file %q content = %q, want %q", sdaSchedPath, string(gotSDA), "none")
	}

	gotLoop, err := os.ReadFile(loopSchedPath)
	if err != nil {
		t.Fatalf("os.ReadFile(%q) failed: %v", loopSchedPath, err)
	}
	if string(gotLoop) != "mq-deadline" {
		t.Errorf("scheduler file %q content = %q, want %q", loopSchedPath, string(gotLoop), "mq-deadline")
	}
}

func TestIOSchedOpenError(t *testing.T) {
	tmpDir := t.TempDir()
	oldSysBlockPath := sysBlockPath
	oldOpenFile := openFile
	sysBlockPath = filepath.Join(tmpDir, "sys", "block")
	t.Cleanup(func() {
		sysBlockPath = oldSysBlockPath
		openFile = oldOpenFile
	})

	prepareMQScheduler(t, sysBlockPath, "sda", "mq-deadline")

	openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		return nil, &os.PathError{Op: "open", Path: name, Err: syscall.EACCES}
	}

	err := moduleSetup(t.Context(), nil)
	if !errors.Is(err, syscall.EACCES) {
		t.Fatalf("moduleSetup(ctx, nil) = %v, want error wrapping %v", err, syscall.EACCES)
	}
}
