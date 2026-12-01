//  Copyright 2026 Google LLC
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

package metadatasshkey

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GoogleCloudPlatform/google-guest-agent/internal/accounts"
	"golang.org/x/sys/unix"
)

func TestCheckTrustedDirStat(t *testing.T) {
	tests := []struct {
		name           string
		st             unix.Stat_t
		wantUID        int
		enforceRoot    bool
		allowRootOwner bool
		wantErr        bool
	}{
		{
			name:           "user_owned_0750_allowed",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0750, Uid: 1001, Gid: 1001},
			wantUID:        1001,
			enforceRoot:    true,
			allowRootOwner: true,
			wantErr:        false,
		},
		{
			name:           "user_owned_group_writable_upg_allowed",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0775, Uid: 1001, Gid: 1001},
			wantUID:        1001,
			enforceRoot:    true,
			allowRootOwner: true,
			wantErr:        false,
		},
		{
			name:           "world_writable_rejected_even_with_sticky",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | unix.S_ISVTX | 0777, Uid: 1001},
			wantUID:        1001,
			enforceRoot:    true,
			allowRootOwner: true,
			wantErr:        true,
		},
		{
			name:           "root_owned_0755_allowed",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0755, Uid: 0, Gid: 0},
			wantUID:        1001,
			enforceRoot:    true,
			allowRootOwner: true,
			wantErr:        false,
		},
		{
			name:           "root_owned_root_group_writable_allowed",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0775, Uid: 0, Gid: 0},
			wantUID:        1001,
			enforceRoot:    true,
			allowRootOwner: true,
			wantErr:        false,
		},
		{
			name:           "root_user_root_owned_non_root_group_writable_rejected",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0775, Uid: 0, Gid: 100},
			wantUID:        0,
			enforceRoot:    true,
			allowRootOwner: true,
			wantErr:        true,
		},
		{
			name:           "root_owned_non_root_group_writable_rejected",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0775, Uid: 0, Gid: 100},
			wantUID:        1001,
			enforceRoot:    true,
			allowRootOwner: true,
			wantErr:        true,
		},
		{
			name:           "foreign_uid_rejected",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0700, Uid: 1002, Gid: 1002},
			wantUID:        1001,
			enforceRoot:    true,
			allowRootOwner: true,
			wantErr:        true,
		},
		{
			name:           "negative_uid_non_root_dir_rejected",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0700, Uid: 1002, Gid: 1002},
			wantUID:        -1,
			enforceRoot:    true,
			allowRootOwner: true,
			wantErr:        true,
		},
		{
			name:           "negative_uid_root_dir_allowed",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0755, Uid: 0, Gid: 0},
			wantUID:        -1,
			enforceRoot:    true,
			allowRootOwner: true,
			wantErr:        false,
		},
		{
			name:           "negative_uid_root_group_writable_rejected",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0775, Uid: 0, Gid: 100},
			wantUID:        -1,
			enforceRoot:    true,
			allowRootOwner: true,
			wantErr:        true,
		},
		{
			name:           "uid_uint32_truncation_rejected",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0700, Uid: 1, Gid: 1},
			wantUID:        (1 << 32) + 1,
			enforceRoot:    true,
			allowRootOwner: true,
			wantErr:        true,
		},
		{
			name:           "symlink_root_owned_rejected_for_non_root_user",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0755, Uid: 0, Gid: 0},
			wantUID:        1001,
			enforceRoot:    true,
			allowRootOwner: false,
			wantErr:        true,
		},
		{
			name:           "symlink_root_owned_allowed_for_root_user",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0700, Uid: 0, Gid: 0},
			wantUID:        0,
			enforceRoot:    true,
			allowRootOwner: false,
			wantErr:        false,
		},
		{
			name:           "symlink_user_owned_allowed",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0700, Uid: 1001, Gid: 1001},
			wantUID:        1001,
			enforceRoot:    true,
			allowRootOwner: false,
			wantErr:        false,
		},
		{
			name:           "not_enforced_foreign_uid_allowed",
			st:             unix.Stat_t{Mode: unix.S_IFDIR | 0777, Uid: 1002, Gid: 1002},
			wantUID:        1001,
			enforceRoot:    false,
			allowRootOwner: true,
			wantErr:        false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := checkTrustedDirStat(&tc.st, tc.wantUID, tc.enforceRoot, tc.allowRootOwner)
			if (err != nil) != tc.wantErr {
				t.Errorf("checkTrustedDirStat(%+v, %d, %t, %t) err = %v, wantErr %t", tc.st, tc.wantUID, tc.enforceRoot, tc.allowRootOwner, err, tc.wantErr)
			}
		})
	}
}

func TestOpenHomeDirRejectsInvalidPaths(t *testing.T) {
	tests := []struct {
		name    string
		homeDir string
	}{
		{name: "relative_path", homeDir: "relative/home"},
		{name: "root_dir", homeDir: "/"},
		{name: "dotdot_to_root", homeDir: "/home/.."},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fd, err := openHomeDir(tc.homeDir, os.Getuid(), true)
			if err == nil {
				_ = unix.Close(fd)
				t.Fatalf("openHomeDir(%q) = nil, want error", tc.homeDir)
			}
		})
	}
}

func TestOpenHomeDirAllowsAncestorSymlink(t *testing.T) {
	base := t.TempDir()
	realHomeRoot := filepath.Join(base, "real_home")
	realAlice := filepath.Join(realHomeRoot, "alice")
	if err := os.MkdirAll(realAlice, 0750); err != nil {
		t.Fatalf("os.MkdirAll(%q) = %v", realAlice, err)
	}
	homeLink := filepath.Join(base, "home")
	if err := os.Symlink(realHomeRoot, homeLink); err != nil {
		t.Fatalf("os.Symlink(%q, %q) = %v", realHomeRoot, homeLink, err)
	}

	fd, err := openHomeDir(filepath.Join(homeLink, "alice"), os.Getuid(), true)
	if err != nil {
		t.Fatalf("openHomeDir() = %v, want nil", err)
	}
	if err := unix.Close(fd); err != nil {
		t.Errorf("unix.Close(%d) = %v", fd, err)
	}
}

func TestOpenHomeDirEnforcesOwnerAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "alice")
	if err := os.Mkdir(dir, 0750); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", dir, err)
	}
	ownerUID := os.Geteuid()
	if ownerUID == 0 {
		ownerUID = 1001
		if err := os.Chown(dir, ownerUID, ownerUID); err != nil {
			t.Fatalf("os.Chown(%q, %d, %d) = %v", dir, ownerUID, ownerUID, err)
		}
	}

	fd, err := openHomeDir(dir, ownerUID, true)
	if err != nil {
		t.Fatalf("openHomeDir(%q, %d, true) = %v, want nil", dir, ownerUID, err)
	}
	if err := unix.Close(fd); err != nil {
		t.Errorf("unix.Close(%d) = %v", fd, err)
	}

	if fd, err := openHomeDir(dir, ownerUID+1, true); err == nil {
		_ = unix.Close(fd)
		t.Errorf("openHomeDir(%q, %d, true) = nil, want owner error", dir, ownerUID+1)
	}

	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatalf("os.Chmod(%q, 0777) = %v", dir, err)
	}
	if fd, err := openHomeDir(dir, ownerUID, true); err == nil {
		_ = unix.Close(fd)
		t.Errorf("openHomeDir(%q, 0777) = nil, want world-writable error", dir)
	}
}

func TestOpenHomeDirSymlink(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	if err := os.Mkdir(realDir, 0750); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", realDir, err)
	}
	symlinkHome := filepath.Join(base, "alice_link")
	if err := os.Symlink(realDir, symlinkHome); err != nil {
		t.Fatalf("os.Symlink() = %v", err)
	}

	fd, err := openHomeDir(symlinkHome, os.Getuid(), true)
	if err != nil {
		t.Fatalf("openHomeDir(%q, selfUID, true) = %v, want nil", symlinkHome, err)
	}
	if err := unix.Close(fd); err != nil {
		t.Errorf("unix.Close(%d) = %v", fd, err)
	}

	if fd, err := openHomeDir(symlinkHome, os.Getuid()+1, true); err == nil {
		_ = unix.Close(fd)
		t.Errorf("openHomeDir(%q, otherUID, true) = nil, want owner error", symlinkHome)
	}

	if err := os.Chmod(realDir, 0777); err != nil {
		t.Fatalf("os.Chmod(%q, 0777) = %v", realDir, err)
	}
	if fd, err := openHomeDir(symlinkHome, os.Getuid(), true); err == nil {
		_ = unix.Close(fd)
		t.Errorf("openHomeDir(%q, 0777 target) = nil, want world-writable error", symlinkHome)
	}
}

func TestOpenOrCreateSSHDirEnforcesOwnerAndPermissions(t *testing.T) {
	homeDir := filepath.Join(t.TempDir(), "alice")
	sshDir := filepath.Join(homeDir, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		t.Fatalf("os.MkdirAll(%q) = %v", sshDir, err)
	}
	ownerUID := os.Geteuid()
	ownerGID := os.Getegid()
	if ownerUID == 0 {
		ownerUID = 1001
		ownerGID = 1001
		if err := os.Chown(homeDir, ownerUID, ownerGID); err != nil {
			t.Fatalf("os.Chown(%q, %d, %d) = %v", homeDir, ownerUID, ownerGID, err)
		}
		if err := os.Chown(sshDir, ownerUID, ownerGID); err != nil {
			t.Fatalf("os.Chown(%q, %d, %d) = %v", sshDir, ownerUID, ownerGID, err)
		}
	}

	homeFD, err := openHomeDir(homeDir, ownerUID, true)
	if err != nil {
		t.Fatalf("openHomeDir(%q) = %v", homeDir, err)
	}
	defer func() {
		if err := unix.Close(homeFD); err != nil {
			t.Errorf("unix.Close(homeFD) = %v", err)
		}
	}()

	fd, err := openOrCreateSSHDir(homeFD, ownerUID, ownerGID, false, true)
	if err != nil {
		t.Fatalf("openOrCreateSSHDir(%d, true) = %v, want nil", ownerUID, err)
	}
	if err := unix.Close(fd); err != nil {
		t.Errorf("unix.Close(%d) = %v", fd, err)
	}

	if fd, err := openOrCreateSSHDir(homeFD, ownerUID+1, ownerGID, false, true); err == nil {
		_ = unix.Close(fd)
		t.Errorf("openOrCreateSSHDir(%d, true) = nil, want owner error", ownerUID+1)
	}

	if err := os.Chmod(sshDir, 0777); err != nil {
		t.Fatalf("os.Chmod(%q, 0777) = %v", sshDir, err)
	}
	if fd, err := openOrCreateSSHDir(homeFD, ownerUID, ownerGID, false, true); err == nil {
		_ = unix.Close(fd)
		t.Errorf("openOrCreateSSHDir(0777) = nil, want world-writable error")
	}
}

func TestOpenOrCreateSSHDirSymlinkOwnerEnforcement(t *testing.T) {
	base := t.TempDir()
	targetDir := filepath.Join(base, "target_ssh")
	if err := os.Mkdir(targetDir, 0700); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", targetDir, err)
	}
	homeDir := filepath.Join(base, "alice")
	if err := os.Mkdir(homeDir, 0750); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", homeDir, err)
	}
	if err := os.Symlink(targetDir, filepath.Join(homeDir, ".ssh")); err != nil {
		t.Fatalf("os.Symlink() = %v", err)
	}

	homeFD, err := openHomeDir(homeDir, os.Getuid(), true)
	if err != nil {
		t.Fatalf("openHomeDir(%q) = %v", homeDir, err)
	}
	defer func() {
		if err := unix.Close(homeFD); err != nil {
			t.Errorf("unix.Close(homeFD) = %v", err)
		}
	}()

	fd, err := openOrCreateSSHDir(homeFD, os.Getuid(), os.Getgid(), false, true)
	if err != nil {
		t.Fatalf("openOrCreateSSHDir(symlink selfUID) = %v, want nil", err)
	}
	if err := unix.Close(fd); err != nil {
		t.Errorf("unix.Close(%d) = %v", fd, err)
	}

	if fd, err := openOrCreateSSHDir(homeFD, os.Getuid()+1, os.Getgid(), true, true); err == nil {
		_ = unix.Close(fd)
		t.Errorf("openOrCreateSSHDir(symlink otherUID) = nil, want owner error")
	}
}

func TestOpenOrCreateSSHDirRemovesDirOnChownFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("skipping non-root chown failure test when running as root")
	}
	homeDir := filepath.Join(t.TempDir(), "alice")
	if err := os.Mkdir(homeDir, 0750); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", homeDir, err)
	}
	homeFD, err := openHomeDir(homeDir, os.Getuid(), false)
	if err != nil {
		t.Fatalf("openHomeDir(%q) = %v", homeDir, err)
	}
	defer func() {
		if err := unix.Close(homeFD); err != nil {
			t.Errorf("unix.Close(homeFD) = %v", err)
		}
	}()

	if fd, err := openOrCreateSSHDir(homeFD, 0, 0, true, false); err == nil {
		_ = unix.Close(fd)
		t.Fatalf("openOrCreateSSHDir(uid=0, gid=0) = nil, want chown error")
	}
	if _, err := os.Lstat(filepath.Join(homeDir, ".ssh")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("os.Lstat(.ssh) = %v, want os.ErrNotExist after chown rollback", err)
	}
}

func TestIsEmptyDirFD(t *testing.T) {
	dir := t.TempDir()
	fd, err := openAtNoFollow(unix.AT_FDCWD, dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatalf("openAtNoFollow(%q) = %v", dir, err)
	}
	defer func() {
		if err := unix.Close(fd); err != nil {
			t.Errorf("unix.Close(%d) = %v", fd, err)
		}
	}()

	empty, err := isEmptyDirFD(fd)
	if err != nil {
		t.Fatalf("isEmptyDirFD(empty) = %v, want nil", err)
	}
	if !empty {
		t.Errorf("isEmptyDirFD(empty) = false, want true")
	}

	if err := os.WriteFile(filepath.Join(dir, "existing"), []byte("x"), 0600); err != nil {
		t.Fatalf("os.WriteFile() = %v", err)
	}
	empty, err = isEmptyDirFD(fd)
	if err != nil {
		t.Fatalf("isEmptyDirFD(non-empty) = %v, want nil", err)
	}
	if empty {
		t.Errorf("isEmptyDirFD(non-empty) = true, want false")
	}
}

func TestUpdateSSHKeysCreatesStrictModes(t *testing.T) {
	initTestSudoersConfig(t)
	homeDir := filepath.Join(t.TempDir(), "alice")
	if err := os.Mkdir(homeDir, 0750); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", homeDir, err)
	}

	u := &accounts.User{Username: "alice", HomeDir: homeDir, UID: "-1", GID: "-1"}
	if err := updateSSHKeys(t.Context(), u, []string{"ssh-ed25519 AAAA key1"}); err != nil {
		t.Fatalf("updateSSHKeys() = %v, want nil", err)
	}

	sshInfo, err := os.Stat(filepath.Join(homeDir, ".ssh"))
	if err != nil {
		t.Fatalf("os.Stat(.ssh) = %v", err)
	}
	if got := sshInfo.Mode().Perm(); got != 0700 {
		t.Errorf(".ssh mode = %#o, want 0700", got)
	}

	akInfo, err := os.Stat(filepath.Join(homeDir, ".ssh", "authorized_keys"))
	if err != nil {
		t.Fatalf("os.Stat(authorized_keys) = %v", err)
	}
	if got := akInfo.Mode().Perm(); got != 0600 {
		t.Errorf("authorized_keys mode = %#o, want 0600", got)
	}
}

func TestUpdateSSHKeysRemovesTempFileOnChownFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("skipping non-root chown failure test when running as root")
	}
	initTestSudoersConfig(t)
	homeDir := filepath.Join(t.TempDir(), "alice")
	sshDir := filepath.Join(homeDir, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		t.Fatalf("os.MkdirAll(%q) = %v", sshDir, err)
	}

	u := &accounts.User{Username: "alice", HomeDir: homeDir, UID: "0", GID: "0"}
	if err := updateSSHKeys(t.Context(), u, []string{"ssh-ed25519 AAAA key1"}); err == nil {
		t.Fatalf("updateSSHKeys() = nil, want error on temp-file chown failure")
	}
	entries, err := os.ReadDir(sshDir)
	if err != nil {
		t.Fatalf("os.ReadDir(%q) = %v", sshDir, err)
	}
	if len(entries) != 0 {
		t.Errorf("updateSSHKeys() left %d entries in %q, want 0", len(entries), sshDir)
	}
}

func TestUpdateSSHKeysRejectsRegularFileSSHDir(t *testing.T) {
	initTestSudoersConfig(t)
	homeDir := filepath.Join(t.TempDir(), "alice")
	if err := os.Mkdir(homeDir, 0750); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", homeDir, err)
	}
	sshFile := filepath.Join(homeDir, ".ssh")
	if err := os.WriteFile(sshFile, []byte("not-a-dir"), 0600); err != nil {
		t.Fatalf("os.WriteFile(%q) = %v", sshFile, err)
	}

	u := &accounts.User{Username: "alice", HomeDir: homeDir, UID: "-1", GID: "-1"}
	if err := updateSSHKeys(t.Context(), u, []string{"ssh-ed25519 AAAA key1"}); err == nil {
		t.Fatalf("updateSSHKeys() = nil, want error for regular file at .ssh")
	}
	got, err := os.ReadFile(sshFile)
	if err != nil {
		t.Fatalf("os.ReadFile(%q) = %v", sshFile, err)
	}
	if string(got) != "not-a-dir" {
		t.Errorf("regular file at .ssh = %q, want %q", got, "not-a-dir")
	}
}

func TestUpdateSSHKeysRejectsFIFOSSHDir(t *testing.T) {
	initTestSudoersConfig(t)
	homeDir := filepath.Join(t.TempDir(), "alice")
	if err := os.Mkdir(homeDir, 0750); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", homeDir, err)
	}
	fifoPath := filepath.Join(homeDir, ".ssh")
	if err := unix.Mkfifo(fifoPath, 0600); err != nil {
		t.Fatalf("unix.Mkfifo(%q) = %v", fifoPath, err)
	}

	u := &accounts.User{Username: "alice", HomeDir: homeDir, UID: "-1", GID: "-1"}
	if err := updateSSHKeys(t.Context(), u, []string{"ssh-ed25519 AAAA key1"}); err == nil {
		t.Fatalf("updateSSHKeys() = nil, want immediate error for FIFO at .ssh")
	}
}

func TestUpdateSSHKeysDeprovisionMissingSSHDir(t *testing.T) {
	initTestSudoersConfig(t)
	homeDir := filepath.Join(t.TempDir(), "alice")
	if err := os.Mkdir(homeDir, 0750); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", homeDir, err)
	}

	u := &accounts.User{Username: "alice", HomeDir: homeDir, UID: "-1", GID: "-1"}
	if err := updateSSHKeys(t.Context(), u, nil); err != nil {
		t.Fatalf("updateSSHKeys(keys=nil) = %v, want nil", err)
	}
	if _, err := os.Lstat(filepath.Join(homeDir, ".ssh")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("os.Lstat(.ssh) = %v, want os.ErrNotExist", err)
	}
}

func TestUpdateSSHKeysDeprovisionRemovesSymlinkAuthorizedKeys(t *testing.T) {
	initTestSudoersConfig(t)
	base := t.TempDir()
	victimFile := filepath.Join(base, "victim_secret")
	if err := os.WriteFile(victimFile, []byte("DO_NOT_DELETE\n"), 0600); err != nil {
		t.Fatalf("os.WriteFile(%q) = %v", victimFile, err)
	}

	homeDir := filepath.Join(base, "alice")
	sshDir := filepath.Join(homeDir, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		t.Fatalf("os.MkdirAll(%q) = %v", sshDir, err)
	}
	akLink := filepath.Join(sshDir, "authorized_keys")
	if err := os.Symlink(victimFile, akLink); err != nil {
		t.Fatalf("os.Symlink(%q, %q) = %v", victimFile, akLink, err)
	}

	u := &accounts.User{Username: "alice", HomeDir: homeDir, UID: "-1", GID: "-1"}
	if err := updateSSHKeys(t.Context(), u, nil); err != nil {
		t.Fatalf("updateSSHKeys(keys=nil) = %v, want nil", err)
	}
	if _, err := os.Lstat(akLink); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("os.Lstat(%q) = %v, want os.ErrNotExist", akLink, err)
	}
	got, err := os.ReadFile(victimFile)
	if err != nil {
		t.Fatalf("os.ReadFile(%q) = %v", victimFile, err)
	}
	if string(got) != "DO_NOT_DELETE\n" {
		t.Errorf("victim file = %q, want %q", got, "DO_NOT_DELETE\n")
	}
}

func TestWriteSSHKeysPinnedRotatesUserOwnedSymlinkSSHDir(t *testing.T) {
	homeDir := filepath.Join(t.TempDir(), "alice")
	realSSH := filepath.Join(homeDir, ".ssh_real")
	if err := os.MkdirAll(realSSH, 0700); err != nil {
		t.Fatalf("os.MkdirAll(%q) = %v", realSSH, err)
	}
	if err := os.WriteFile(filepath.Join(realSSH, "authorized_keys"), []byte("# Added by Google\nssh-ed25519 AAAA old\n"), 0600); err != nil {
		t.Fatalf("os.WriteFile() = %v", err)
	}
	if err := os.Symlink(realSSH, filepath.Join(homeDir, ".ssh")); err != nil {
		t.Fatalf("os.Symlink() = %v", err)
	}

	if err := writeSSHKeysPinnedWithEnforce(homeDir, os.Getuid(), os.Getgid(), []string{"ssh-ed25519 AAAA new"}, true); err != nil {
		t.Fatalf("writeSSHKeysPinnedWithEnforce() = %v, want nil", err)
	}
	got, err := os.ReadFile(filepath.Join(realSSH, "authorized_keys"))
	if err != nil {
		t.Fatalf("os.ReadFile() = %v", err)
	}
	if strings.Contains(string(got), "old") || !strings.Contains(string(got), "new") {
		t.Errorf("authorized_keys = %q, want old key replaced by new key", got)
	}
}

func TestWriteSSHKeysPinnedDeprovisionUserOwnedSymlinkSSHDir(t *testing.T) {
	homeDir := filepath.Join(t.TempDir(), "alice")
	realSSH := filepath.Join(homeDir, ".ssh_real")
	if err := os.MkdirAll(realSSH, 0700); err != nil {
		t.Fatalf("os.MkdirAll(%q) = %v", realSSH, err)
	}
	akPath := filepath.Join(realSSH, "authorized_keys")
	if err := os.WriteFile(akPath, []byte("# Added by Google\nssh-ed25519 AAAA old\n"), 0600); err != nil {
		t.Fatalf("os.WriteFile() = %v", err)
	}
	sshLink := filepath.Join(homeDir, ".ssh")
	if err := os.Symlink(realSSH, sshLink); err != nil {
		t.Fatalf("os.Symlink() = %v", err)
	}

	if err := writeSSHKeysPinnedWithEnforce(homeDir, os.Getuid(), os.Getgid(), nil, true); err != nil {
		t.Fatalf("writeSSHKeysPinnedWithEnforce(keys=nil) = %v, want nil", err)
	}
	if _, err := os.Lstat(akPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("os.Lstat(%q) = %v, want os.ErrNotExist", akPath, err)
	}
	if _, err := os.Lstat(sshLink); err != nil {
		t.Errorf("os.Lstat(%q) = %v, want symlink preserved", sshLink, err)
	}
}

func TestWriteSSHKeysPinnedRejectsUntrustedSymlinkSSHDirOnWrite(t *testing.T) {
	base := t.TempDir()
	victimDir := filepath.Join(base, "victim")
	if err := os.Mkdir(victimDir, 0755); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", victimDir, err)
	}
	if err := os.Chmod(victimDir, 0777); err != nil {
		t.Fatalf("os.Chmod(%q, 0777) = %v", victimDir, err)
	}

	homeDir := filepath.Join(base, "alice")
	if err := os.Mkdir(homeDir, 0750); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", homeDir, err)
	}
	if err := os.Symlink(victimDir, filepath.Join(homeDir, ".ssh")); err != nil {
		t.Fatalf("os.Symlink() = %v", err)
	}

	if err := writeSSHKeysPinnedWithEnforce(homeDir, os.Getuid(), os.Getgid(), []string{"ssh-ed25519 AAAA key1"}, true); err == nil {
		t.Fatalf("writeSSHKeysPinnedWithEnforce() = nil, want error for untrusted symlinked .ssh")
	}
	entries, err := os.ReadDir(victimDir)
	if err != nil {
		t.Fatalf("os.ReadDir(%q) = %v", victimDir, err)
	}
	if len(entries) != 0 {
		t.Errorf("victim directory has %d entries, want 0", len(entries))
	}
}

func TestWriteSSHKeysPinnedDeprovisionUnlinksUntrustedSymlinkSSHDir(t *testing.T) {
	base := t.TempDir()
	victimDir := filepath.Join(base, "victim")
	if err := os.Mkdir(victimDir, 0755); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", victimDir, err)
	}
	if err := os.Chmod(victimDir, 0777); err != nil {
		t.Fatalf("os.Chmod(%q, 0777) = %v", victimDir, err)
	}
	victimFile := filepath.Join(victimDir, "authorized_keys")
	if err := os.WriteFile(victimFile, []byte("DO_NOT_DELETE\n"), 0600); err != nil {
		t.Fatalf("os.WriteFile(%q) = %v", victimFile, err)
	}

	homeDir := filepath.Join(base, "alice")
	if err := os.Mkdir(homeDir, 0750); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", homeDir, err)
	}
	sshLink := filepath.Join(homeDir, ".ssh")
	if err := os.Symlink(victimDir, sshLink); err != nil {
		t.Fatalf("os.Symlink() = %v", err)
	}

	if err := writeSSHKeysPinnedWithEnforce(homeDir, os.Getuid(), os.Getgid(), nil, true); err != nil {
		t.Fatalf("writeSSHKeysPinnedWithEnforce(keys=nil) = %v, want nil", err)
	}
	if _, err := os.Lstat(sshLink); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("os.Lstat(%q) = %v, want symlink removed", sshLink, err)
	}
	if _, err := os.Lstat(victimFile); err != nil {
		t.Errorf("victim file %q was removed or inaccessible: %v", victimFile, err)
	}
}

func TestWriteSSHKeysPinnedDeprovisionUnlinksDanglingSymlinkSSHDir(t *testing.T) {
	base := t.TempDir()
	homeDir := filepath.Join(base, "alice")
	if err := os.Mkdir(homeDir, 0750); err != nil {
		t.Fatalf("os.Mkdir(%q) = %v", homeDir, err)
	}
	sshLink := filepath.Join(homeDir, ".ssh")
	if err := os.Symlink(filepath.Join(base, "does-not-exist"), sshLink); err != nil {
		t.Fatalf("os.Symlink() = %v", err)
	}

	if err := writeSSHKeysPinnedWithEnforce(homeDir, os.Getuid(), os.Getgid(), nil, true); err != nil {
		t.Fatalf("writeSSHKeysPinnedWithEnforce(keys=nil) = %v, want nil", err)
	}
	if _, err := os.Lstat(sshLink); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("os.Lstat(%q) = %v, want dangling symlink removed", sshLink, err)
	}
}

func TestIsAllowedAuthorizedKeysOwner(t *testing.T) {
	tests := []struct {
		name     string
		fileUID  uint32
		fileMode uint32
		wantUID  int
		want     bool
	}{
		{
			name:     "user_owned_0600",
			fileUID:  1001,
			fileMode: 0600,
			wantUID:  1001,
			want:     true,
		},
		{
			name:     "user_owned_0644",
			fileUID:  1001,
			fileMode: 0644,
			wantUID:  1001,
			want:     true,
		},
		{
			name:     "root_owned_world_readable_0644",
			fileUID:  0,
			fileMode: 0644,
			wantUID:  1001,
			want:     true,
		},
		{
			name:     "root_owned_secret_0600_rejected",
			fileUID:  0,
			fileMode: 0600,
			wantUID:  1001,
			want:     false,
		},
		{
			name:     "root_owned_group_readable_0640_rejected",
			fileUID:  0,
			fileMode: 0640,
			wantUID:  1001,
			want:     false,
		},
		{
			name:     "root_owned_0600_for_root_user",
			fileUID:  0,
			fileMode: 0600,
			wantUID:  0,
			want:     true,
		},
		{
			name:     "other_user_owned_0644_rejected",
			fileUID:  1002,
			fileMode: 0644,
			wantUID:  1001,
			want:     false,
		},
		{
			name:     "user_owned_group_writable_0660_rejected",
			fileUID:  1001,
			fileMode: 0660,
			wantUID:  1001,
			want:     false,
		},
		{
			name:     "user_owned_world_writable_0666_rejected",
			fileUID:  1001,
			fileMode: 0666,
			wantUID:  1001,
			want:     false,
		},
		{
			name:     "root_owned_group_writable_0664_rejected",
			fileUID:  0,
			fileMode: 0664,
			wantUID:  1001,
			want:     false,
		},
		{
			name:     "root_owned_world_writable_0666_rejected",
			fileUID:  0,
			fileMode: 0666,
			wantUID:  0,
			want:     false,
		},
		{
			name:     "negative_uid_user_owned_rejected",
			fileUID:  1001,
			fileMode: 0600,
			wantUID:  -1,
			want:     false,
		},
		{
			name:     "negative_uid_root_secret_rejected",
			fileUID:  0,
			fileMode: 0600,
			wantUID:  -1,
			want:     false,
		},
		{
			name:     "negative_uid_root_world_readable_rejected",
			fileUID:  0,
			fileMode: 0644,
			wantUID:  -1,
			want:     false,
		},
		{
			name:     "uid_uint32_truncation_rejected",
			fileUID:  1,
			fileMode: 0600,
			wantUID:  (1 << 32) + 1,
			want:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := isAllowedAuthorizedKeysOwner(tc.fileUID, tc.fileMode, tc.wantUID)
			if got != tc.want {
				t.Errorf("isAllowedAuthorizedKeysOwner(%d, %#o, %d) = %t, want %t", tc.fileUID, tc.fileMode, tc.wantUID, got, tc.want)
			}
		})
	}
}

func TestUpdateSSHKeysRejectsSymlinkFile(t *testing.T) {
	initTestSudoersConfig(t)
	base := t.TempDir()
	secretPath := filepath.Join(base, "target_file")
	const secretContent = "existing-target-content\n"
	if err := os.WriteFile(secretPath, []byte(secretContent), 0600); err != nil {
		t.Fatalf("os.WriteFile(%q) = %v", secretPath, err)
	}

	homeDir := filepath.Join(base, "alice")
	sshDir := filepath.Join(homeDir, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		t.Fatalf("os.MkdirAll(%q) = %v", sshDir, err)
	}
	akPath := filepath.Join(sshDir, "authorized_keys")
	if err := os.Symlink(secretPath, akPath); err != nil {
		t.Fatalf("os.Symlink(%q, %q) = %v", secretPath, akPath, err)
	}

	u := &accounts.User{Username: "alice", HomeDir: homeDir, UID: "-1", GID: "-1"}
	if err := updateSSHKeys(t.Context(), u, []string{"ssh-ed25519 AAAA key1"}); err == nil {
		t.Fatalf("updateSSHKeys() = nil, want error for symlinked authorized_keys")
	}

	info, err := os.Lstat(akPath)
	if err != nil {
		t.Fatalf("os.Lstat(%q) = %v", akPath, err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("authorized_keys was replaced (mode %v), want original symlink untouched", info.Mode())
	}
	gotSecret, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatalf("os.ReadFile(%q) = %v", secretPath, err)
	}
	if string(gotSecret) != secretContent {
		t.Errorf("secret file = %q, want %q", string(gotSecret), secretContent)
	}
}

func TestUpdateSSHKeysRejectsFIFO(t *testing.T) {
	initTestSudoersConfig(t)
	homeDir := filepath.Join(t.TempDir(), "alice")
	sshDir := filepath.Join(homeDir, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		t.Fatalf("os.MkdirAll(%q) = %v", sshDir, err)
	}
	fifoPath := filepath.Join(sshDir, "authorized_keys")
	if err := unix.Mkfifo(fifoPath, 0600); err != nil {
		t.Fatalf("unix.Mkfifo(%q) = %v", fifoPath, err)
	}

	u := &accounts.User{Username: "alice", HomeDir: homeDir, UID: "-1", GID: "-1"}
	if err := updateSSHKeys(t.Context(), u, []string{"ssh-ed25519 AAAA key1"}); err == nil {
		t.Fatalf("updateSSHKeys() = nil, want error for FIFO authorized_keys")
	}
	info, err := os.Lstat(fifoPath)
	if err != nil {
		t.Fatalf("os.Lstat(%q) = %v", fifoPath, err)
	}
	if info.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("os.Lstat(%q) mode = %v, want named pipe untouched", fifoPath, info.Mode())
	}
}

func TestUpdateSSHKeysRejectsHardlink(t *testing.T) {
	initTestSudoersConfig(t)
	base := t.TempDir()
	secretPath := filepath.Join(base, "linked_file")
	const wantContent = "existing-link-content\n"
	if err := os.WriteFile(secretPath, []byte(wantContent), 0600); err != nil {
		t.Fatalf("os.WriteFile(%q) = %v", secretPath, err)
	}

	homeDir := filepath.Join(base, "alice")
	sshDir := filepath.Join(homeDir, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		t.Fatalf("os.MkdirAll(%q) = %v", sshDir, err)
	}
	akPath := filepath.Join(sshDir, "authorized_keys")
	if err := os.Link(secretPath, akPath); err != nil {
		t.Fatalf("os.Link(%q, %q) = %v", secretPath, akPath, err)
	}

	u := &accounts.User{Username: "alice", HomeDir: homeDir, UID: "-1", GID: "-1"}
	if err := updateSSHKeys(t.Context(), u, []string{"ssh-ed25519 AAAA key1"}); err == nil {
		t.Fatalf("updateSSHKeys() = nil, want error for hardlinked authorized_keys")
	}
	srcInfo, err := os.Lstat(secretPath)
	if err != nil {
		t.Fatalf("os.Lstat(%q) = %v", secretPath, err)
	}
	akInfo, err := os.Lstat(akPath)
	if err != nil {
		t.Fatalf("os.Lstat(%q) = %v", akPath, err)
	}
	if !os.SameFile(srcInfo, akInfo) {
		t.Errorf("os.SameFile(%q, %q) = false, want hardlink untouched", secretPath, akPath)
	}
	gotSecret, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatalf("os.ReadFile(%q) = %v", secretPath, err)
	}
	if string(gotSecret) != wantContent {
		t.Errorf("linked file = %q, want %q", string(gotSecret), wantContent)
	}
}

func TestReadAuthorizedKeysAtRejectsDisallowedOwner(t *testing.T) {
	sshDir := t.TempDir()
	akPath := filepath.Join(sshDir, "authorized_keys")
	if err := os.WriteFile(akPath, []byte("ssh-ed25519 AAAA key1\n"), 0600); err != nil {
		t.Fatalf("os.WriteFile(%q) = %v", akPath, err)
	}

	sshFD, err := unix.Open(sshDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("unix.Open(%q) = %v", sshDir, err)
	}
	defer unix.Close(sshFD)

	otherUID := os.Getuid() + 1
	if _, err := readAuthorizedKeysAt(sshFD, otherUID, true); err == nil {
		t.Fatalf("readAuthorizedKeysAt(sshFD, %d, true) = nil, want error", otherUID)
	}
}

func TestReadAuthorizedKeysAtAllowsMatchingOwner(t *testing.T) {
	sshDir := t.TempDir()
	akPath := filepath.Join(sshDir, "authorized_keys")
	const wantContent = "ssh-ed25519 AAAA key1\n"
	if err := os.WriteFile(akPath, []byte(wantContent), 0600); err != nil {
		t.Fatalf("os.WriteFile(%q) = %v", akPath, err)
	}

	sshFD, err := unix.Open(sshDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("unix.Open(%q) = %v", sshDir, err)
	}
	defer unix.Close(sshFD)

	selfUID := os.Getuid()
	gotBytes, err := readAuthorizedKeysAt(sshFD, selfUID, true)
	if err != nil {
		t.Fatalf("readAuthorizedKeysAt(sshFD, %d, true) = %v, want nil", selfUID, err)
	}
	if string(gotBytes) != wantContent {
		t.Errorf("readAuthorizedKeysAt(sshFD, %d, true) = %q, want %q", selfUID, string(gotBytes), wantContent)
	}
}

func TestReadAuthorizedKeysAtRejectsOversizedFile(t *testing.T) {
	sshDir := t.TempDir()
	akPath := filepath.Join(sshDir, "authorized_keys")
	if err := os.WriteFile(akPath, []byte("ssh-ed25519 AAAA key1\n"), 0600); err != nil {
		t.Fatalf("os.WriteFile(%q) = %v", akPath, err)
	}
	if err := os.Truncate(akPath, maxAuthorizedKeysBytes+1); err != nil {
		t.Fatalf("os.Truncate(%q) = %v", akPath, err)
	}

	sshFD, err := unix.Open(sshDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("unix.Open(%q) = %v", sshDir, err)
	}
	defer unix.Close(sshFD)

	if _, err := readAuthorizedKeysAt(sshFD, os.Getuid(), true); err == nil {
		t.Fatalf("readAuthorizedKeysAt() = nil, want error for file exceeding maxAuthorizedKeysBytes")
	}
}

func TestReadAuthorizedKeysAtRejectsNegativeUID(t *testing.T) {
	sshDir := t.TempDir()
	akPath := filepath.Join(sshDir, "authorized_keys")
	if err := os.WriteFile(akPath, []byte("ssh-ed25519 AAAA key1\n"), 0600); err != nil {
		t.Fatalf("os.WriteFile(%q) = %v", akPath, err)
	}

	sshFD, err := unix.Open(sshDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("unix.Open(%q) = %v", sshDir, err)
	}
	defer unix.Close(sshFD)

	if _, err := readAuthorizedKeysAt(sshFD, -1, true); err == nil {
		t.Fatalf("readAuthorizedKeysAt(sshFD, -1, true) = nil, want error")
	}
}

func TestReadAuthorizedKeysAtRejectsWritableMode(t *testing.T) {
	tests := []struct {
		name string
		mode os.FileMode
	}{
		{name: "group_writable_0660", mode: 0660},
		{name: "world_writable_0666", mode: 0666},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sshDir := t.TempDir()
			akPath := filepath.Join(sshDir, "authorized_keys")
			if err := os.WriteFile(akPath, []byte("ssh-ed25519 AAAA key1\n"), 0600); err != nil {
				t.Fatalf("os.WriteFile(%q) = %v", akPath, err)
			}
			if err := os.Chmod(akPath, tc.mode); err != nil {
				t.Fatalf("os.Chmod(%q, %#o) = %v", akPath, tc.mode, err)
			}

			sshFD, err := unix.Open(sshDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
			if err != nil {
				t.Fatalf("unix.Open(%q) = %v", sshDir, err)
			}
			defer unix.Close(sshFD)

			if _, err := readAuthorizedKeysAt(sshFD, os.Getuid(), true); err == nil {
				t.Fatalf("readAuthorizedKeysAt(sshFD, %d, true) = nil, want error for mode %#o", os.Getuid(), tc.mode)
			}
		})
	}
}
