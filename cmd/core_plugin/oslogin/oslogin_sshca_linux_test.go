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

package oslogin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/GoogleCloudPlatform/google-guest-agent/internal/events"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/metadata"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/pipewatcher"
	"github.com/google/go-cmp/cmp"
)

func TestInputData(t *testing.T) {
	tmpDir := t.TempDir()
	pipeFilePath := filepath.Join(tmpDir, "pipe")

	pipeFile, err := os.Create(pipeFilePath)
	if err != nil {
		t.Fatalf("os.Create(%q) failed: %v", pipeFilePath, err)
	}
	defer pipeFile.Close()

	pipeFilePath2 := filepath.Join(tmpDir, "pipe2")
	pipeFile2, err := os.Create(pipeFilePath2)
	if err != nil {
		t.Fatalf("os.Create(%q) failed: %v", pipeFilePath2, err)
	}
	defer pipeFile2.Close()

	tests := []struct {
		name         string
		evData       *events.EventData
		certificates *Certificates
		want         bool
		wantError    bool
		wantNoop     bool
	}{
		{
			name: "with-error",
			evData: &events.EventData{
				Error: errors.New("error"),
			},
			want:      false,
			wantError: true,
			wantNoop:  true,
		},
		{
			name: "with-invalid-data",
			evData: &events.EventData{
				Data: []byte("invalid-data"),
			},
			want:      false,
			wantError: true,
			wantNoop:  true,
		},
		{
			name: "valid-data",
			evData: &events.EventData{
				Data: pipewatcher.NewPipeData(pipeFile, func() {}),
			},
			want:      true,
			wantError: true,
			wantNoop:  false,
		},
		{
			name: "valid-data-with-cert",
			evData: &events.EventData{
				Data: pipewatcher.NewPipeData(pipeFile2, func() {}),
			},
			want:      true,
			wantError: false,
			wantNoop:  false,
			certificates: &Certificates{
				Certs: []TrustedCert{
					TrustedCert{
						PublicKey: "foobar",
					},
				},
			},
		},
		{
			name: "valid-data-with-cert-nopipe",
			evData: &events.EventData{
				Data: pipewatcher.NewPipeData(nil, func() {}),
			},
			want:      true,
			wantError: true,
			wantNoop:  false,
			certificates: &Certificates{
				Certs: []TrustedCert{
					TrustedCert{
						PublicKey: "foobar",
					},
				},
			},
		},
	}

	ctx := context.Background()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := &mdsTestClient{
				certs: tc.certificates,
			}

			sub := newPipeEventHandler("subscriber-id,"+tc.name, client)
			defer sub.Close()

			got, noop, err := sub.writeFile(ctx, "evType", nil, tc.evData)
			if (err != nil) != tc.wantError {
				t.Errorf("writeFile(ctx, 'evType', nil, %v) returned error: %v, want error: %t", tc.evData, err, tc.wantError)
			}
			if noop != tc.wantNoop {
				t.Errorf("writeFile(ctx, 'evType', nil, %v) returned noop: %t, want noop: %t", tc.evData, noop, tc.wantNoop)
			}
			if got != tc.want {
				t.Errorf("writeFile(ctx, 'evType', nil, %v) = %v, want %v", tc.evData, got, tc.want)
			}
		})
	}
}

type mdsTestClient struct {
	certs   *Certificates
	rawJSON string
}

func (m *mdsTestClient) Get(context.Context) (*metadata.Descriptor, error) {
	return nil, fmt.Errorf("not implemented")
}

func (m *mdsTestClient) GetKey(ctx context.Context, key string, headers map[string]string) (string, error) {
	if key != "oslogin/certificates" {
		return "", fmt.Errorf("non supported key: %q", key)
	}

	if m.rawJSON != "" {
		return m.rawJSON, nil
	}

	if m.certs == nil {
		return "", fmt.Errorf("no certs defined")
	}

	data, err := json.Marshal(m.certs)
	if err != nil {
		return "", fmt.Errorf("json.Marshal(%v) failed: %v", m.certs, err)
	}

	return string(data), nil
}

func (m *mdsTestClient) GetKeyRecursive(context.Context, string) (string, error) {
	return "", fmt.Errorf("not implemented")
}

func (m *mdsTestClient) Watch(context.Context) (*metadata.Descriptor, error) {
	return nil, fmt.Errorf("not implemented")
}

func (m *mdsTestClient) WriteGuestAttributes(context.Context, string, string) error {
	return fmt.Errorf("not implemented")
}

func TestOSLoginMDSCertificatesWireJSON(t *testing.T) {
	rawMDSJSON := `{
  "trustedCertificateAuthorities": [
    {"publicKey": "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAITest1"},
    {"publicKey": "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQTest2"}
  ],
  "nextPageToken": "next-page-token"
}`
	client := &mdsTestClient{rawJSON: rawMDSJSON}

	got, err := osloginMDSCertificates(t.Context(), client)
	if err != nil {
		t.Fatalf("osloginMDSCertificates(ctx, client) failed unexpectedly: %v", err)
	}

	want := &Certificates{
		Certs: []TrustedCert{
			{PublicKey: "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAITest1"},
			{PublicKey: "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQTest2"},
		},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("osloginMDSCertificates(ctx, client) diff (-want +got):\n%s", diff)
	}
}

func TestSSHCAPipePermissionsAndRead(t *testing.T) {
	if sshcaPipeWatcherOpts.Mode != 0644 {
		t.Fatalf("sshcaPipeWatcherOpts.Mode = %#o, want 0644", sshcaPipeWatcherOpts.Mode)
	}

	// Ensure a deterministic umask so Mkfifo mode bits are asserted accurately.
	oldUmask := syscall.Umask(0022)
	t.Cleanup(func() { syscall.Umask(oldUmask) })

	_ = setupTestRunner(t, false)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	pipeDir := filepath.Join(t.TempDir(), "ssh")
	opts := sshcaPipeWatcherOpts
	opts.PipePath = filepath.Join(pipeDir, "oslogin_trustedca.pub")
	opts.ReadEventID = "test-oslogin-sshca-pipe,read"

	watcher := pipewatcher.New("test-oslogin-sshca-watcher", opts)

	type runResult struct {
		data any
		err  error
	}
	runCh := make(chan runResult, 1)
	go func() {
		_, data, err := watcher.Run(ctx, opts.ReadEventID)
		runCh <- runResult{data: data, err: err}
	}()

	var info os.FileInfo
	var err error
	for {
		info, err = os.Stat(opts.PipePath)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			t.Fatalf("os.Stat(%q) failed unexpectedly: %v", opts.PipePath, err)
		}
		select {
		case res := <-runCh:
			t.Fatalf("watcher.Run() returned before creating pipe: %v", res.err)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for pipe %q to be created: %v", opts.PipePath, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}

	if info.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("pipe %q mode = %v, want named pipe", opts.PipePath, info.Mode())
	}
	if got, want := info.Mode().Perm(), os.FileMode(0644); got != want {
		t.Errorf("pipe %q permissions = %#o, want %#o", opts.PipePath, got, want)
	}

	dirInfo, err := os.Stat(pipeDir)
	if err != nil {
		t.Fatalf("os.Stat(%q) failed unexpectedly: %v", pipeDir, err)
	}
	if got, want := dirInfo.Mode().Perm(), os.FileMode(0755); got != want {
		t.Errorf("pipe dir %q permissions = %#o, want %#o", pipeDir, got, want)
	}

	type readResult struct {
		data string
		err  error
	}
	readCh := make(chan readResult, 1)
	go func() {
		f, err := os.OpenFile(opts.PipePath, os.O_RDONLY, 0)
		if err != nil {
			readCh <- readResult{err: err}
			return
		}
		defer f.Close()
		b, err := io.ReadAll(f)
		readCh <- readResult{data: string(b), err: err}
	}()

	var res runResult
	select {
	case res = <-runCh:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for watcher.Run(): %v", ctx.Err())
	}
	if res.err != nil {
		t.Fatalf("watcher.Run() failed unexpectedly: %v", res.err)
	}

	wantCert := "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAITest1"
	client := &mdsTestClient{
		certs: &Certificates{
			Certs: []TrustedCert{{PublicKey: wantCert}},
		},
	}
	handler := newPipeEventHandler("subscriber-id,pipe-perms", client)
	defer handler.Close()

	cont, noop, err := handler.writeFile(ctx, opts.ReadEventID, nil, &events.EventData{Data: res.data})
	if err != nil {
		t.Fatalf("writeFile() failed unexpectedly: %v", err)
	}
	if !cont || noop {
		t.Errorf("writeFile() = (%t, %t), want (true, false)", cont, noop)
	}

	select {
	case got := <-readCh:
		if got.err != nil {
			t.Fatalf("reading from pipe %q failed: %v", opts.PipePath, got.err)
		}
		if got.data != wantCert {
			t.Errorf("pipe content = %q, want %q", got.data, wantCert)
		}
	case <-ctx.Done():
		t.Fatalf("timed out reading from pipe %q: %v", opts.PipePath, ctx.Err())
	}
}
