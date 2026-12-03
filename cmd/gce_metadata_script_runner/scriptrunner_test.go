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

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/cfg"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/metadata"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/run"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/api/option"
)

func TestMain(m *testing.M) {
	if err := cfg.Load(nil); err != nil {
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func TestMdsScriptKeys(t *testing.T) {
	if err := cfg.Load(nil); err != nil {
		t.Fatalf("cfg.Load(nil) failed unexpectedly with error: %v", err)
	}

	getWantedTests := []struct {
		event string
		os    string
		want  []string
	}{
		{
			event: "specialize",
			os:    "windows",
			want:  []string{"sysprep-specialize-script-ps1", "sysprep-specialize-script-cmd", "sysprep-specialize-script-bat", "sysprep-specialize-script-url"},
		},
		{
			event: "startup",
			os:    "windows",
			want:  []string{"windows-startup-script-ps1", "windows-startup-script-cmd", "windows-startup-script-bat", "windows-startup-script-url"},
		},
		{
			event: "shutdown",
			os:    "windows",
			want:  []string{"windows-shutdown-script-ps1", "windows-shutdown-script-cmd", "windows-shutdown-script-bat", "windows-shutdown-script-url"},
		},
		{
			event: "startup",
			os:    "linux",
			want:  []string{"startup-script", "startup-script-url"},
		},
		{
			event: "shutdown",
			os:    "linux",
			want:  []string{"shutdown-script", "shutdown-script-url"},
		},
	}

	for _, tt := range getWantedTests {
		got, err := mdsScriptKeys(tt.event, tt.os)
		if err != nil {
			t.Errorf("mdsScriptKeys(%s, %s) failed unexpectedly with error: %v", tt.event, tt.os, err)
		}
		if got := cmp.Diff(tt.want, got); got != "" {
			t.Errorf("mdsScriptKeys returned unexpected diff (-want +got):\n%s", got)
		}
	}
}

func TestMdsScriptKeysError(t *testing.T) {
	// Reset original value.
	defer cfg.Load(nil)

	tests := []struct {
		desc string
		cfg  string
		arg  string
		os   string
	}{
		{
			desc: "linux_shutdown_disabled",
			cfg: `[MetadataScripts]
			shutdown = false`,
			arg: "shutdown",
			os:  "linux",
		},
		{
			desc: "linux_startup_disabled",
			cfg: `[MetadataScripts]
			startup = false`,
			arg: "startup",
			os:  "linux",
		},
		{
			desc: "unknown_event",
			cfg: `[MetadataScripts]
			startup = true`,
			arg: "unknown-event",
			os:  "linux",
		},
		{
			desc: "windows_shutdown_disabled",
			cfg: `[MetadataScripts]
			shutdown-windows = false`,
			arg: "shutdown",
			os:  "windows",
		},
		{
			desc: "windows_startup_disabled",
			cfg: `[MetadataScripts]
			startup-windows = false`,
			arg: "startup",
			os:  "windows",
		},
		{
			desc: "windows_specialize_disabled",
			cfg: `[MetadataScripts]
			sysprep-specialize = false`,
			arg: "specialize",
			os:  "windows",
		},
	}

	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			if err := cfg.Load([]byte(test.cfg)); err != nil {
				t.Fatalf("cfg.Load(%s) failed unexpectedly with error: %v", test.cfg, err)
			}
			if _, err := mdsScriptKeys(test.arg, test.os); err == nil {
				t.Errorf("mdsScriptKeys(%s, %s) succeeded, want error", test.arg, test.os)
			}
		})
	}
}

func TestParseMetadata(t *testing.T) {
	wantedKeys := []string{
		"sysprep-specialize-script-cmd",
		"sysprep-specialize-script-ps1",
		"sysprep-specialize-script-bat",
		"sysprep-specialize-script-url",
		"startup-script",
	}
	md := map[string]string{
		"sysprep-specialize-script-cmd": "cmd",
		"startup-script-cmd":            "cmd",
		"shutdown-script-ps1":           "ps1",
		"sysprep-specialize-script-url": "url",
		"sysprep-specialize-script-ps1": "ps1",
		"key":                           "value",
		"startup-script":                "",
		"sysprep-specialize-script-bat": "bat",
	}
	want := map[string]string{
		"sysprep-specialize-script-ps1": "ps1",
		"sysprep-specialize-script-cmd": "cmd",
		"sysprep-specialize-script-bat": "bat",
		"sysprep-specialize-script-url": "url",
	}
	got := parseMetadata(md, wantedKeys)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("parseMetadata returned unexpected diff (-want +got):\n%s", diff)
	}
}

type testRunner struct {
	seenCommand string
	seenArgs    []string
	seenMode    run.ExecMode
	throwErr    bool
	runCount    int
}

func (r *testRunner) WithContext(ctx context.Context, opts run.Options) (*run.Result, error) {
	r.runCount++
	r.seenCommand = opts.Name
	r.seenArgs = opts.Args
	r.seenMode = opts.ExecMode

	if r.throwErr {
		return nil, fmt.Errorf("test error")
	}
	out := make(chan string)
	err := make(chan string)
	res := make(chan error, 1)

	go func() {
		out <- "test output"
		err <- "test error"
		res <- nil

		close(out)
		close(err)
		close(res)
	}()

	return &run.Result{OutputScanners: &run.StreamOutput{Result: res, StdOut: out, StdErr: err}}, nil
}

func TestRunScript(t *testing.T) {
	if err := cfg.Load(nil); err != nil {
		t.Fatalf("cfg.Load() failed unexpectedly with error: %v", err)
	}

	psArgs := append(powerShellArgs, "test.ps1")
	cmd := "testcmd"
	var cmdName string
	var cmdArgs []string

	if runtime.GOOS == "linux" {
		cmdName = cfg.Retrieve().MetadataScripts.DefaultShell
		cmdArgs = append(cmdArgs, "-c", cmd)
	} else {
		cmdName = cmd
	}

	tests := []struct {
		name        string
		filePath    string
		wantCommand string
		wantArgs    []string
		wantErr     bool
	}{
		{
			name:        "powershell_script",
			filePath:    "test.ps1",
			wantCommand: "powershell.exe",
			wantArgs:    psArgs,
		},
		{
			name:        "some_command",
			filePath:    cmd,
			wantCommand: cmdName,
			wantArgs:    cmdArgs,
		},
		{
			name:        "some_command",
			filePath:    cmd,
			wantCommand: cmdName,
			wantArgs:    cmdArgs,
			wantErr:     true,
		},
	}

	ctx := context.Background()

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := &testRunner{throwErr: tc.wantErr}
			run.Client = runner
			gotErr := runScript(ctx, tc.filePath, "some-key")
			if tc.wantErr != (gotErr != nil) {
				t.Errorf("runScript(ctx, %s, some-key) error = [%v], want error = %t", tc.filePath, gotErr, tc.wantErr)
			}
			if tc.wantCommand != runner.seenCommand {
				t.Errorf("runScript(ctx, %s, some-key) executed command = %s, want %s", tc.filePath, runner.seenCommand, tc.wantCommand)
			}
			if diff := cmp.Diff(tc.wantArgs, runner.seenArgs); diff != "" {
				t.Errorf("runScript(ctx, %s, some-key) executed with args diff (-want +got):\n%s", tc.filePath, diff)
			}
		})
	}
}

// lateOutputRunner is a fake runner whose command result is ready before its
// output has been read.
type lateOutputRunner struct {
	// outputRead is closed after both output lines are received.
	outputRead chan struct{}
}

func (r *lateOutputRunner) WithContext(ctx context.Context, opts run.Options) (*run.Result, error) {
	stdout := make(chan string)
	stderr := make(chan string)
	result := make(chan error, 1)
	result <- nil
	go func() {
		stdout <- "stdout line"
		stderr <- "stderr line"
		close(r.outputRead)
		close(stdout)
		close(stderr)
	}()
	return &run.Result{OutputScanners: &run.StreamOutput{StdOut: stdout, StdErr: stderr, Result: result}}, nil
}

func TestRunScriptWaitsForOutput(t *testing.T) {
	origClient := run.Client
	t.Cleanup(func() { run.Client = origClient })
	runner := &lateOutputRunner{outputRead: make(chan struct{})}
	run.Client = runner

	if err := runScript(t.Context(), "script", "startup-script"); err != nil {
		t.Fatalf("runScript(ctx, %q, %q) failed: %v", "script", "startup-script", err)
	}
	select {
	case <-runner.outputRead:
	default:
		t.Errorf("runScript(ctx, %q, %q) returned before reading the script output", "script", "startup-script")
	}
}

func TestParseGCS(t *testing.T) {
	tests := []struct {
		desc           string
		path           string
		bucket         string
		object         string
		universeDomain string
	}{
		{
			desc:   "gs_root",
			path:   "gs://bucket/object",
			bucket: "bucket",
			object: "object",
		},
		{
			desc:   "gs_folder_path",
			path:   "gs://bucket/some/object",
			bucket: "bucket",
			object: "some/object",
		},
		{
			desc:   "http_bucket_url",
			path:   "http://bucket.storage.googleapis.com/object",
			bucket: "bucket",
			object: "object",
		},
		{
			desc:   "https_bucket_root_url",
			path:   "https://bucket.storage.googleapis.com/object",
			bucket: "bucket",
			object: "object",
		},
		{
			desc:   "https_bucket_folder_url",
			path:   "https://bucket.storage.googleapis.com/some/object",
			bucket: "bucket",
			object: "some/object",
		},
		{
			desc:   "http_storage_url",
			path:   "http://storage.googleapis.com/bucket/object",
			bucket: "bucket",
			object: "object",
		},
		{
			desc:   "https_storage_url",
			path:   "https://storage.googleapis.com/bucket/object",
			bucket: "bucket",
			object: "object",
		},
		{
			desc:   "http_commondatastorage_url",
			path:   "http://commondatastorage.googleapis.com/bucket/object",
			bucket: "bucket",
			object: "object",
		},
		{
			desc:   "https_commondatastorage_url",
			path:   "https://commondatastorage.googleapis.com/bucket/object",
			bucket: "bucket",
			object: "object",
		},
		{
			desc:   "https_storage_folder_url",
			path:   "https://storage.googleapis.com/bucket/some/object",
			bucket: "bucket",
			object: "some/object",
		},
		{
			desc:   "https_commondatastorage_folder_url",
			path:   "https://commondatastorage.googleapis.com/bucket/some/object",
			bucket: "bucket",
			object: "some/object",
		},
		{
			desc:   "some_random_link",
			path:   "https://test.com/bucket/some/object",
			bucket: "",
			object: "",
		},
		{
			desc:           "non_empty _universe_domain",
			path:           "https://storage.apis-tpclp.goog/bucket/some/object",
			bucket:         "bucket",
			object:         "some/object",
			universeDomain: "apis-tpclp.goog",
		},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			// parseGCS does not support being called with an empty universe domain.
			if tt.universeDomain == "" {
				tt.universeDomain = defaultUniverseDomain
			}
			bucket, object := parseGCS(tt.universeDomain, tt.path)
			if bucket != tt.bucket {
				t.Errorf("parseGCS(%s) = bucket %s, want %s", tt.path, bucket, tt.bucket)
			}
			if object != tt.object {
				t.Errorf("parseGCS(%s) = object %s, want %s", tt.path, object, tt.object)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type countingReadCloser struct {
	io.Reader
	closes *int
}

func (c *countingReadCloser) Close() error {
	*c.closes++
	return nil
}

func newStubHTTPClient(status int, body string, gotURLs *[]string, bodyCloses *int) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			*gotURLs = append(*gotURLs, req.URL.String())
			return &http.Response{
				StatusCode: status,
				Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
				Body:       &countingReadCloser{Reader: strings.NewReader(body), closes: bodyCloses},
				Header:     make(http.Header),
			}, nil
		}),
	}
}

type mdsClient struct {
	throwErr          bool
	toSend            string
	universeDomain    string
	universeDomainErr error
}

func (mds *mdsClient) Get(ctx context.Context) (*metadata.Descriptor, error) {
	return nil, fmt.Errorf("Get() not yet implemented")
}

func (mds *mdsClient) GetKey(ctx context.Context, key string, headers map[string]string) (string, error) {
	if key == "universe/universe-domain" {
		return mds.universeDomain, mds.universeDomainErr
	}
	return "", nil
}

func (mds *mdsClient) GetKeyRecursive(ctx context.Context, key string) (string, error) {
	if mds.throwErr {
		return "", fmt.Errorf("test error")
	}
	if mds.toSend != "" {
		return mds.toSend, nil
	}
	return `{"key1":"value1","key2":"value2"}`, nil
}

func (mds *mdsClient) Watch(ctx context.Context) (*metadata.Descriptor, error) {
	return nil, fmt.Errorf("Watch() not yet implemented")
}

func (mds *mdsClient) WriteGuestAttributes(ctx context.Context, key string, value string) error {
	return fmt.Errorf("WriteGuestattributes() not yet implemented")
}

func TestGetMetadataAttributes(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		desc     string
		throwErr bool
		want     map[string]string
	}{
		{
			desc:     "client_error",
			throwErr: true,
		},
		{
			desc: "client_success",
			want: map[string]string{"key1": "value1", "key2": "value2"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			got, err := getMetadataAttributes(ctx, &mdsClient{throwErr: tc.throwErr}, "")
			if tc.throwErr != (err != nil) {
				t.Errorf("getMetadataAttributes(ctx, client, '') error = [%v], want %t", err, tc.throwErr)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("getMetadataAttributes(ctx, client, '') returned unexpected diff (-want +got):\n%s", diff)
			}
		})
	}
}

func TestNormalizeFilePathForWindows(t *testing.T) {
	tmpFilePath := "C:/Temp/file"

	tests := []struct {
		desc             string
		metadataKey      string
		gcsScriptURLPath string
		want             string
	}{
		{
			desc:             "path_exe_suffix",
			metadataKey:      "windows-startup-script-url",
			gcsScriptURLPath: "gs://gcs-bucket/binary.exe",
			want:             "C:/Temp/file.exe",
		},
		{
			desc:             "path_no_suffix",
			metadataKey:      "windows-startup-script-url",
			gcsScriptURLPath: "gs://gcs-bucket/binary",
			want:             "C:/Temp/file",
		},
		{
			desc:             "path_ps1_suffix",
			metadataKey:      "windows-startup-script-ps1",
			gcsScriptURLPath: "gs://gcs-bucket/binary.ps1",
			want:             "C:/Temp/file.ps1",
		},
		{
			desc:             "path_ps1_key_suffix",
			metadataKey:      "windows-startup-script-ps1",
			gcsScriptURLPath: "gs://gcs-bucket/binary",
			want:             "C:/Temp/file.ps1",
		},
		{
			desc:             "path_bat_suffix",
			metadataKey:      "windows-startup-script-bat",
			gcsScriptURLPath: "gs://gcs-bucket/binary.bat",
			want:             "C:/Temp/file.bat",
		},
		{
			desc:             "path_cmd_suffix",
			metadataKey:      "windows-startup-script-cmd",
			gcsScriptURLPath: "gs://gcs-bucket/binary.cmd",
			want:             "C:/Temp/file.cmd",
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			url := url.URL{Path: tc.gcsScriptURLPath}
			got := normalizeFilePathForWindows(tmpFilePath, tc.metadataKey, &url)
			if got != tc.want {
				t.Errorf("normalizeFilePathForWindows(%s, %s, %s) = %s, want %s", tmpFilePath, tc.metadataKey, url.Path, got, tc.want)
			}
		})
	}
}

func TestDownloadScript(t *testing.T) {
	origHTTPClient := defaultHTTPClient
	origRetryPolicy := defaultRetryPolicy
	t.Cleanup(func() {
		defaultHTTPClient = origHTTPClient
		defaultRetryPolicy = origRetryPolicy
	})
	defaultRetryPolicy.Jitter = time.Millisecond

	var gcsCalls int
	gcsStatus := http.StatusOK
	gcsBadCRC := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gcsCalls++
		if gcsBadCRC {
			w.Header().Set("X-Goog-Hash", "crc32c=AAAAAA==")
			fmt.Fprint(w, "corrupt-prefix")
			return
		}
		if gcsStatus != http.StatusOK {
			w.WriteHeader(gcsStatus)
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer server.Close()

	missingTPCURL := "https://storage.example-tpc.goog/tpc-bucket/missing.sh"
	tests := []struct {
		name           string
		universeDomain string
		path           string
		gcsStatus      int
		gcsBadCRC      bool
		httpStatus     int
		httpBody       string
		wantGCSCalled  bool
		wantHTTPURLs   []string
		wantContent    string
		wantErrSubstr  []string
	}{
		{
			name:           "gs_path_succeeds_without_fallback",
			universeDomain: defaultUniverseDomain,
			path:           "gs://bucket/object",
			gcsStatus:      http.StatusOK,
			httpStatus:     http.StatusInternalServerError,
			wantGCSCalled:  true,
			wantContent:    "ok",
		},
		{
			name:           "http_path_direct",
			universeDomain: defaultUniverseDomain,
			path:           "https://example.com/script.sh",
			gcsStatus:      http.StatusOK,
			httpStatus:     http.StatusOK,
			httpBody:       "ok",
			wantHTTPURLs:   []string{"https://example.com/script.sh"},
			wantContent:    "ok",
		},
		{
			name:           "tpc_gs_url_fallback",
			universeDomain: "example-tpc.goog",
			path:           "gs://tpc-bucket/dir/script.sh",
			gcsStatus:      http.StatusUnauthorized,
			httpStatus:     http.StatusOK,
			httpBody:       "tpc-body",
			wantGCSCalled:  true,
			wantHTTPURLs:   []string{"https://storage.example-tpc.goog/tpc-bucket/dir/script.sh"},
			wantContent:    "tpc-body",
		},
		{
			name:           "tpc_storage_url_fallback",
			universeDomain: "example-tpc.goog",
			path:           "https://tpc-bucket.storage.example-tpc.goog/script.sh",
			gcsStatus:      http.StatusUnauthorized,
			httpStatus:     http.StatusOK,
			httpBody:       "tpc-http",
			wantGCSCalled:  true,
			wantHTTPURLs:   []string{"https://storage.example-tpc.goog/tpc-bucket/script.sh"},
			wantContent:    "tpc-http",
		},
		{
			name:           "tpc_partial_gcs_write_truncated_before_fallback",
			universeDomain: "example-tpc.goog",
			path:           "gs://tpc-bucket/corrupt.sh",
			gcsStatus:      http.StatusOK,
			gcsBadCRC:      true,
			httpStatus:     http.StatusOK,
			httpBody:       "clean-fallback",
			wantGCSCalled:  true,
			wantHTTPURLs:   []string{"https://storage.example-tpc.goog/tpc-bucket/corrupt.sh"},
			wantContent:    "clean-fallback",
		},
		{
			name:           "tpc_fallback_failure_joins_errors",
			universeDomain: "example-tpc.goog",
			path:           "gs://tpc-bucket/missing.sh",
			gcsStatus:      http.StatusUnauthorized,
			httpStatus:     http.StatusNotFound,
			wantGCSCalled:  true,
			wantHTTPURLs:   []string{missingTPCURL, missingTPCURL, missingTPCURL},
			wantErrSubstr:  []string{"from GCS bucket [tpc-bucket]", missingTPCURL},
		},
		{
			name:           "tpc_gdu_url_skips_gcs_client",
			universeDomain: "example-tpc.goog",
			path:           "https://storage.googleapis.com/other/script.sh",
			gcsStatus:      http.StatusUnauthorized,
			httpStatus:     http.StatusOK,
			httpBody:       "direct-http",
			wantHTTPURLs:   []string{"https://storage.googleapis.com/other/script.sh"},
			wantContent:    "direct-http",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gcsCalls = 0
			gcsStatus = tt.gcsStatus
			gcsBadCRC = tt.gcsBadCRC

			var gotHTTPURLs []string
			var bodyCloses int
			defaultHTTPClient = newStubHTTPClient(tt.httpStatus, tt.httpBody, &gotHTTPURLs, &bodyCloses)

			ctx := t.Context()
			testStorageClient, err := storage.NewClient(ctx, option.WithHTTPClient(&http.Client{}), option.WithEndpoint(server.URL))
			if err != nil {
				t.Fatalf("storage.NewClient() failed: %v", err)
			}
			t.Cleanup(func() {
				if err := testStorageClient.Close(); err != nil {
					t.Errorf("testStorageClient.Close() failed: %v", err)
				}
			})
			ctx = context.WithValue(ctx, overrideStorageClient, testStorageClient)

			file := filepath.Join(t.TempDir(), "out")
			out, err := os.OpenFile(file, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0755)
			if err != nil {
				t.Fatalf("os.OpenFile(%q) failed: %v", file, err)
			}
			t.Cleanup(func() {
				if err := out.Close(); err != nil {
					t.Errorf("out.Close() failed: %v", err)
				}
			})

			err = downloadScript(ctx, tt.universeDomain, tt.path, out)
			if wantErr := len(tt.wantErrSubstr) > 0; (err != nil) != wantErr {
				t.Fatalf("downloadScript(ctx, %q, %q) err = %v, wantErr = %t", tt.universeDomain, tt.path, err, wantErr)
			}
			if got := gcsCalls > 0; got != tt.wantGCSCalled {
				t.Errorf("downloadScript(ctx, %q, %q) GCS called = %t (%d calls), want %t", tt.universeDomain, tt.path, got, gcsCalls, tt.wantGCSCalled)
			}
			if diff := cmp.Diff(tt.wantHTTPURLs, gotHTTPURLs); diff != "" {
				t.Errorf("downloadScript(ctx, %q, %q) HTTP URLs diff (-want +got):\n%s", tt.universeDomain, tt.path, diff)
			}
			if bodyCloses != len(tt.wantHTTPURLs) {
				t.Errorf("downloadScript(ctx, %q, %q) response body closes = %d, want %d", tt.universeDomain, tt.path, bodyCloses, len(tt.wantHTTPURLs))
			}
			if err != nil {
				for _, sub := range tt.wantErrSubstr {
					if !strings.Contains(err.Error(), sub) {
						t.Errorf("downloadScript(ctx, %q, %q) err = %q, want substring %q", tt.universeDomain, tt.path, err.Error(), sub)
					}
				}
				return
			}
			got, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("os.ReadFile(%q) failed: %v", file, err)
			}
			if string(got) != tt.wantContent {
				t.Errorf("downloadScript(ctx, %q, %q) wrote %q, want %q", tt.universeDomain, tt.path, string(got), tt.wantContent)
			}
		})
	}
}

func TestDownloadURL(t *testing.T) {
	ctx := context.Background()
	ctr := make(map[string]int)
	// No need to wait longer, override for testing.
	defaultRetryPolicy.Jitter = time.Millisecond

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /retry should succeed within 2 retries; /fail should always fail.
		if (r.URL.Path == "/retry" && ctr["/retry"] != 1) || strings.Contains(r.URL.Path, "fail") {
			w.WriteHeader(400)
		}

		w.Write([]byte(r.URL.Path))
		ctr[r.URL.Path] = ctr[r.URL.Path] + 1
	}))
	defer server.Close()

	tests := []struct {
		name    string
		key     string
		wantErr bool
		retries int
	}{
		{
			name:    "succeed_immediately",
			key:     "/immediate_download",
			wantErr: false,
			retries: 1,
		},
		{
			name:    "succeed_after_retry",
			key:     "/retry",
			wantErr: false,
			retries: 2,
		},
		{
			name:    "fail_retry_exhaust",
			key:     "/fail",
			wantErr: true,
			retries: 3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := os.OpenFile(filepath.Join(t.TempDir(), tt.name), os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0755)
			if err != nil {
				t.Fatalf("Failed to setup test file: %v", err)
			}
			defer f.Close()
			url := server.URL + tt.key
			if err := downloadURL(ctx, url, f); (err != nil) != tt.wantErr {
				t.Errorf("downloadURL(ctx, %s, %s) error = [%v], wantErr %t", url, f.Name(), err, tt.wantErr)
			}

			if !tt.wantErr {
				gotBytes, err := os.ReadFile(f.Name())
				if err != nil {
					t.Errorf("failed to read output file %q, with error: %v", f.Name(), err)
				}
				if string(gotBytes) != tt.key {
					t.Errorf("downloadURL(ctx, %s, %s) wrote = [%s], want [%s]", url, f.Name(), string(gotBytes), tt.key)
				}
			}

			if ctr[tt.key] != tt.retries {
				t.Errorf("downloadURL(ctx, %s, %s) retried [%d] times, should have returned after [%d] retries", url, f.Name(), ctr[tt.key], tt.retries)
			}
		})
	}
}

func TestDownloadGSURL(t *testing.T) {
	ctx := context.Background()
	ctr := make(map[string]int)
	// No need to wait longer, override for testing.
	defaultRetryPolicy.Jitter = time.Millisecond
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Println("got request for:", r.URL)
		// Fake error for invalid object request.
		if strings.Contains(r.URL.Path, "invalid") {
			w.WriteHeader(404)
		}
		w.Write([]byte(r.URL.Path))
		ctr[r.URL.Path] = ctr[r.URL.Path] + 1
	}))
	defer server.Close()

	httpClient := &http.Client{Transport: &http.Transport{}}

	tests := []struct {
		name    string
		bucket  string
		object  string
		wantErr bool
		retries int
	}{
		{
			name:    "valid_object",
			bucket:  "valid",
			object:  "obj1",
			wantErr: false,
			retries: 1,
		},
		{
			name:    "invalid_object",
			bucket:  "invalid",
			object:  "obj1",
			wantErr: true,
			retries: 3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testStorageClient, err := storage.NewClient(ctx, option.WithHTTPClient(httpClient), option.WithEndpoint(server.URL))
			if err != nil {
				t.Fatalf("Failed to setup test storage client, err: %+v", err)
			}
			defer testStorageClient.Close()

			ctx = context.WithValue(ctx, overrideStorageClient, testStorageClient)
			f, err := os.OpenFile(filepath.Join(t.TempDir(), tt.name), os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0755)
			if err != nil {
				t.Fatalf("Failed to setup test file: %v", err)
			}
			defer f.Close()

			if err := downloadGSURL(ctx, "", tt.bucket, tt.object, f); (err != nil) != tt.wantErr {
				t.Errorf("downloadGSURL(ctx, %s, %s, %s) error = [%+v], wantErr %t", tt.bucket, tt.object, f.Name(), err, tt.wantErr)
			}

			want := fmt.Sprintf("/%s/%s", tt.bucket, tt.object)

			if !tt.wantErr {
				gotBytes, err := os.ReadFile(f.Name())
				if err != nil {
					t.Errorf("failed to read output file %q, with error: %v", f.Name(), err)
				}

				if string(gotBytes) != want {
					t.Errorf("downloadGSURL(ctx, %s, %s, %s) wrote = [%s], want [%s]", tt.bucket, tt.object, f.Name(), string(gotBytes), want)
				}
			}

			if ctr[want] != tt.retries {
				t.Errorf("downloadGSURL(ctx, %s, %s, %s) retried [%d] times, should have returned after [%d] retries", tt.bucket, tt.object, f.Name(), ctr[want], tt.retries)
			}
		})
	}
}

func TestDownloadURLCanceledContext(t *testing.T) {
	origHTTPClient := defaultHTTPClient
	origRetryPolicy := defaultRetryPolicy
	t.Cleanup(func() {
		defaultHTTPClient = origHTTPClient
		defaultRetryPolicy = origRetryPolicy
	})
	defaultRetryPolicy.Jitter = time.Millisecond

	var calls int
	defaultHTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			return nil, errors.New("request context was not canceled")
		}),
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	f, err := os.OpenFile(filepath.Join(t.TempDir(), "out"), os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0755)
	if err != nil {
		t.Fatalf("os.OpenFile() failed: %v", err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Errorf("f.Close() failed: %v", err)
		}
	})

	const targetURL = "https://storage.example-tpc.goog/bucket/script.sh"
	err = downloadURL(ctx, targetURL, f)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("downloadURL(canceledCtx, %q) err = %v, want %v", targetURL, err, context.Canceled)
	}
	if calls != 1 {
		t.Errorf("downloadURL(canceledCtx, %q) attempts = %d, want 1", targetURL, calls)
	}
}

func TestWaitForDNS(t *testing.T) {
	origLookup := lookupHost
	origPolicy := dnsRetryPolicy
	t.Cleanup(func() {
		lookupHost = origLookup
		dnsRetryPolicy = origPolicy
	})
	dnsRetryPolicy.MaxAttempts = 3
	dnsRetryPolicy.Jitter = time.Millisecond

	tests := []struct {
		name           string
		universeDomain string
		failAttempts   int
		wantHosts      []string
		wantErr        bool
	}{
		{name: "default_universe", universeDomain: "googleapis.com", wantHosts: []string{"storage.googleapis.com"}},
		{name: "tpc_universe", universeDomain: "example-tpc.goog", wantHosts: []string{"storage.example-tpc.goog"}},
		{name: "retries_then_succeeds", universeDomain: "example-tpc.goog", failAttempts: 1, wantHosts: []string{"storage.example-tpc.goog", "storage.example-tpc.goog"}},
		{name: "exhausts_retries", universeDomain: "example-tpc.goog", failAttempts: 3, wantHosts: []string{"storage.example-tpc.goog", "storage.example-tpc.goog", "storage.example-tpc.goog"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotHosts []string
			lookupHost = func(ctx context.Context, host string) ([]string, error) {
				gotHosts = append(gotHosts, host)
				if len(gotHosts) <= tt.failAttempts {
					return nil, errors.New("dns error")
				}
				return []string{"127.0.0.1"}, nil
			}

			err := waitForDNS(t.Context(), tt.universeDomain)
			if (err != nil) != tt.wantErr {
				t.Fatalf("waitForDNS(ctx, %q) err = %v, wantErr = %t", tt.universeDomain, err, tt.wantErr)
			}
			if diff := cmp.Diff(tt.wantHosts, gotHosts); diff != "" {
				t.Errorf("waitForDNS(ctx, %q) lookup hosts diff (-want +got):\n%s", tt.universeDomain, diff)
			}
		})
	}
}

func TestHandleEvent(t *testing.T) {
	origLookup := lookupHost
	origDNSPolicy := dnsRetryPolicy
	origHTTPClient := defaultHTTPClient
	origRetryPolicy := defaultRetryPolicy
	origRunClient := run.Client
	t.Cleanup(func() {
		lookupHost = origLookup
		dnsRetryPolicy = origDNSPolicy
		defaultHTTPClient = origHTTPClient
		defaultRetryPolicy = origRetryPolicy
		run.Client = origRunClient
	})
	dnsRetryPolicy.MaxAttempts = 2
	dnsRetryPolicy.Jitter = time.Millisecond
	defaultRetryPolicy.Jitter = time.Millisecond

	config := fmt.Sprintf("[MetadataScripts]\nstartup = true\nstartup-windows = true\nrun_dir = %s", t.TempDir())
	if err := cfg.Load([]byte(config)); err != nil {
		t.Fatalf("cfg.Load() failed: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	// linux - wantedKeys:  [startup-script startup-script-url]
	// windows - wantedKeys: [windows-startup-script-ps1 windows-startup-script-cmd windows-startup-script-bat windows-startup-script-url]
	cmdKey, urlKey := "startup-script", "startup-script-url"
	if runtime.GOOS == "windows" {
		cmdKey, urlKey = "windows-startup-script-cmd", "windows-startup-script-url"
	}
	const directURL = "https://example.com/script.sh"
	toSendCmd := fmt.Sprintf(`{%q:"echo"}`, cmdKey)
	toSendURL := fmt.Sprintf(`{%q:%q}`, urlKey, directURL)
	toSendTPC := fmt.Sprintf(`{%q:"gs://tpc-bucket/init"}`, urlKey)
	toSendMixed := fmt.Sprintf(`{%q:"echo",%q:"gs://tpc-bucket/init"}`, cmdKey, urlKey)

	tests := []struct {
		name              string
		toSend            string
		universeDomain    string
		universeDomainErr error
		dnsFail           bool
		wantDNSHost       string
		wantHTTPURLs      []string
		wantRunCount      int
	}{
		{
			name:         "run_cmd",
			toSend:       toSendCmd,
			wantRunCount: 1,
		},
		{
			name:           "run_url",
			toSend:         toSendURL,
			universeDomain: defaultUniverseDomain,
			wantDNSHost:    "storage.googleapis.com",
			wantHTTPURLs:   []string{directURL},
			wantRunCount:   1,
		},
		{
			name:              "run_url_mds_404_defaults_to_gdu",
			toSend:            toSendURL,
			universeDomainErr: metadata.ErrNotFound,
			wantDNSHost:       "storage.googleapis.com",
			wantHTTPURLs:      []string{directURL},
			wantRunCount:      1,
		},
		{
			name:              "run_mixed_mds_503_skips_url_runs_inline",
			toSend:            toSendMixed,
			universeDomainErr: errors.New("503 service unavailable"),
			wantRunCount:      1,
		},
		{
			name:         "run_mixed_empty_universe_skips_url_runs_inline",
			toSend:       toSendMixed,
			wantRunCount: 1,
		},
		{
			name:           "run_url_tpc_dns_and_fallback",
			toSend:         toSendTPC,
			universeDomain: "  example-tpc.goog\n",
			wantDNSHost:    "storage.example-tpc.goog",
			wantHTTPURLs:   []string{"https://storage.example-tpc.goog/tpc-bucket/init"},
			wantRunCount:   1,
		},
		{
			name:           "run_url_tpc_dns_failure_aborts_download",
			toSend:         toSendTPC,
			universeDomain: "example-tpc.goog",
			dnsFail:        true,
			wantDNSHost:    "storage.example-tpc.goog",
		},
		{
			name: "skip_no_keys",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotDNSHost string
			lookupHost = func(ctx context.Context, host string) ([]string, error) {
				gotDNSHost = host
				if tt.dnsFail {
					return nil, errors.New("no such host")
				}
				return []string{"127.0.0.1"}, nil
			}

			var gotHTTPURLs []string
			var bodyCloses int
			defaultHTTPClient = newStubHTTPClient(http.StatusOK, "echo", &gotHTTPURLs, &bodyCloses)

			runner := &testRunner{}
			run.Client = runner

			ctx := t.Context()
			testStorageClient, err := storage.NewClient(ctx, option.WithHTTPClient(&http.Client{}), option.WithEndpoint(server.URL))
			if err != nil {
				t.Fatalf("storage.NewClient() failed: %v", err)
			}
			t.Cleanup(func() {
				if err := testStorageClient.Close(); err != nil {
					t.Errorf("testStorageClient.Close() failed: %v", err)
				}
			})

			client := &mdsClient{toSend: tt.toSend, universeDomain: tt.universeDomain, universeDomainErr: tt.universeDomainErr}
			if err := handleEvent(context.WithValue(ctx, overrideStorageClient, testStorageClient), client, "startup"); err != nil {
				t.Errorf("handleEvent(ctx, %+v, %q) err = %v, want nil", client, "startup", err)
			}
			if gotDNSHost != tt.wantDNSHost {
				t.Errorf("handleEvent(ctx, %+v, %q) DNS host = %q, want %q", client, "startup", gotDNSHost, tt.wantDNSHost)
			}
			if diff := cmp.Diff(tt.wantHTTPURLs, gotHTTPURLs); diff != "" {
				t.Errorf("handleEvent(ctx, %+v, %q) HTTP URLs diff (-want +got):\n%s", client, "startup", diff)
			}
			if bodyCloses != len(tt.wantHTTPURLs) {
				t.Errorf("handleEvent(ctx, %+v, %q) response body closes = %d, want %d", client, "startup", bodyCloses, len(tt.wantHTTPURLs))
			}
			if runner.runCount != tt.wantRunCount {
				t.Errorf("handleEvent(ctx, %+v, %q) run count = %d, want %d", client, "startup", runner.runCount, tt.wantRunCount)
			}
		})
	}
}
