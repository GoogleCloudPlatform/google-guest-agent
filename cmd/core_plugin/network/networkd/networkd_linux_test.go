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

package networkd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GoogleCloudPlatform/google-guest-agent/internal/cfg"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/ethernet"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/nic"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/service"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/run"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/utils/file"
	"github.com/google/go-cmp/cmp"
	"gopkg.in/ini.v1"
)

// mockSystemd is the test systemd-networkd implementation to use for testing.
var (
	mockSystemd = Module{
		networkCtlKeys: DefaultNetworkCtlKeys,
		priority:       1,
	}
)

// systemdTestOpts is a wrapper for all options to set for test setup.
type systemdTestOpts struct {
	// lookPathOpts contains options for lookPath mocking.
	lookPathOpts systemdLookPathOpts

	// runnerOpts contains options for run mocking.
	runnerOpts systemdRunnerOpts
}

// testNetworkdConfig is a wrapper for the systemd-networkd config file.
// This is used to parse the config file and compare it to the expected values.
type testNetworkdConfig struct {
	// Match is the systemd-networkd ini file's [Match] section.
	Match networkdMatchConfig

	// Network is the systemd-networkd ini file's [Network] section.
	Network networkdNetworkConfig

	// DHCPv4 is the systemd-networkd ini file's [DHCPv4] section.
	DHCPv4 *networkdDHCPConfig `ini:",omitempty"`

	// DHCPv6 is the systemd-networkd ini file's [DHCPv4] section.
	DHCPv6 *networkdDHCPConfig `ini:",omitempty"`

	// Link is the systemd-networkd init file's [Link] section.
	Link *networkdLinkConfig `ini:",omitempty"`

	// Route specifies the routes to be installed for this network.
	Route *[]*networkdRoute `ini:",omitempty,nonunique"`
}

// systemdLookPathOpts contains options for lookPath mocking.
type systemdLookPathOpts struct {
	// returnErr indicates whether to return error.
	returnErr bool

	// returnValue indicates the return value for mocking.
	returnValue bool
}

// systemdVersionOpts are options for running `networkctl --version`.
type systemdVersionOpts struct {
	// returnErr indicates whether the command should return an error.
	returnErr bool

	// version indicates the version to return when running the command.
	version int
}

// systemdStatusOpts are options for running `networkctl status iface`.
type systemdStatusOpts struct {
	// returnValue indicates whether to return a configured or non-configured
	// interface.
	returnValue bool

	// returnErr indicates whether to return an error for JSON status output.
	returnErr bool

	// hasKey determines whether the configuredKey should be included or not.
	hasKey bool

	// configuredKey indicates what key to use for determining the configured
	// state when returnErr is false.
	configuredKey string

	// state overrides the JSON state string for configuredKey when non-empty.
	state string

	// textOutput provides plain-text output for `networkctl status iface`.
	textOutput string

	// textReturnErr forces `networkctl status iface` plain-text output to fail.
	textReturnErr bool
}

// systemdRunnerOpts are options to set for initializing the MockRunner.
type systemdRunnerOpts struct {
	// versionOpts are options for when running `networkctl --version`
	versionOpts systemdVersionOpts

	// isActiveErr is an option for running `systemctl is-active systemd-networkd.service`
	// isActiveErr indicates whether to return an error when running the command.
	isActiveErr bool

	// statusOpts are options for running `networkctl status iface --json=short`
	statusOpts systemdStatusOpts
}

// systemdMockRunner is the Mock Runner to use for testing.
type systemdMockRunner struct {
	// versionOpts are options for when running `networkctl --version`
	versionOpts systemdVersionOpts

	// isActiveErr is an option for running `systemctl is-active systemd-networkd.service`
	// isActiveErr indicates whether to return an error when running the command.
	isActiveErr bool

	// statusOpts are options for running `networkctl status iface --json=short`
	statusOpts systemdStatusOpts
}

func (s systemdMockRunner) WithContext(ctx context.Context, opts run.Options) (*run.Result, error) {
	if opts.OutputType == run.OutputCombined || opts.OutputType == run.OutputNone {
		return nil, nil
	}

	argsStr := strings.Join(opts.Args, " ")
	if opts.Name == "networkctl" && argsStr == "--version" {
		verOpts := s.versionOpts
		if verOpts.returnErr {
			return nil, &exec.ExitError{}
		}
		return &run.Result{
			Output: fmt.Sprintf("systemd %v (%v-1.0)\n+TEST +ESTT +STTE +TTES", verOpts.version, verOpts.version),
		}, nil
	}
	if opts.Name == "systemctl" && argsStr == "is-active systemd-networkd.service" {
		if s.isActiveErr {
			return nil, &exec.ExitError{}
		}
		return &run.Result{Output: "active"}, nil
	}
	if opts.Name == "networkctl" && argsStr == "status iface --json=short" {
		statusOpts := s.statusOpts

		if statusOpts.returnErr {
			return nil, &exec.ExitError{}
		}
		if statusOpts.state != "" {
			mockOut := fmt.Sprintf(`{"Name": "iface", %q: %q}`, statusOpts.configuredKey, statusOpts.state)
			return &run.Result{Output: mockOut}, nil
		}
		if statusOpts.returnValue {
			mockOut := fmt.Sprintf(`{"Name": "iface", "%s": "%s"}`, statusOpts.configuredKey, "configured")
			return &run.Result{
				Output: mockOut,
			}, nil
		}

		if statusOpts.hasKey {
			mockOut := fmt.Sprintf(`{"Name": "iface", "%s": "%s"}`, statusOpts.configuredKey, "unmanaged")
			return &run.Result{
				Output: mockOut,
			}, nil
		}
		mockOut := `{"Name": "iface"}`
		return &run.Result{
			Output: mockOut,
		}, nil
	}
	if opts.Name == "networkctl" && argsStr == "status iface" {
		statusOpts := s.statusOpts
		if statusOpts.textReturnErr || statusOpts.textOutput == "" {
			return nil, &exec.ExitError{}
		}
		return &run.Result{Output: statusOpts.textOutput}, nil
	}

	return nil, &exec.ExitError{}
}

// runMock is the Mock Runner to use for testing.
type runMock struct {
	seenOpts []run.Options
	callback func(ctx context.Context, opts run.Options) (*run.Result, error)
}

func (r *runMock) WithContext(ctx context.Context, opts run.Options) (*run.Result, error) {
	r.seenOpts = append(r.seenOpts, opts)
	return r.callback(ctx, opts)
}

// systemdTestSetup sets up the environment before each test.
func systemdTestSetup(t *testing.T, opts systemdTestOpts) {
	t.Helper()
	mockDir := path.Join(t.TempDir(), "systemd", "network")
	mockSystemd.configDir = mockDir

	runnerOpts := opts.runnerOpts
	lookPathOpts := opts.lookPathOpts

	// Create the temporary directory.
	if err := os.MkdirAll(mockDir, 0755); err != nil {
		t.Fatalf("failed to create mock network config directory: %v", err)
	}

	if lookPathOpts.returnErr {
		execLookPath = func(name string) (string, error) {
			return "", fmt.Errorf("mock error finding path")
		}
	} else if lookPathOpts.returnValue {
		execLookPath = func(name string) (string, error) {
			return name, nil
		}
	} else {
		execLookPath = func(name string) (string, error) {
			return "", exec.ErrNotFound
		}
	}

	run.Client = &systemdMockRunner{
		versionOpts: runnerOpts.versionOpts,
		isActiveErr: runnerOpts.isActiveErr,
		statusOpts:  runnerOpts.statusOpts,
	}
}

// systemdTestTearDown cleans up after each test.
func systemdTestTearDown(t *testing.T) {
	t.Helper()

	execLookPath = exec.LookPath
	run.Client = &run.Runner{}
}

func TestNewService(t *testing.T) {
	service := NewService()
	if service == nil {
		t.Fatalf("NewService() returned nil")
	}
	if service.ID != ServiceID {
		t.Fatalf("NewService() returned service with ID %v, want %v", service.ID, ServiceID)
	}
}

func TestConfigure(t *testing.T) {
	tests := []struct {
		name        string
		dir         string
		expectedDir string
	}{
		{
			name:        "default",
			expectedDir: DefaultConfigDir,
		},
		{
			name:        "custom",
			dir:         "/test/dir",
			expectedDir: "/test/dir",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg.Load(nil)

			if tc.dir != "" {
				cfg.Retrieve().Unstable.SystemdConfigDir = tc.dir
			}
			mod := DefaultModule()
			mod.Configure(context.Background())

			if mod.configDir != tc.expectedDir {
				t.Errorf("defaultModule() configDir = %s, want %s", mod.configDir, tc.expectedDir)
			}
		})
	}
}

// TestSystemdNetworkdIsManaging tests whether IsManaging behaves correctly given some
// mock environment setup.
func TestSystemdNetworkdIsManaging(t *testing.T) {
	tests := []struct {
		// name is the name of the test.
		name string

		// opts are the options to set for test environment setup.
		opts systemdTestOpts

		// expectedRes is the expected return value of IsManaging()
		expectedRes bool

		// expectErr determines whether an error is expected.
		expectErr bool
	}{
		// networkctl does not exist.
		{
			name: "no-networkctl",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{
					returnValue: false,
				},
			},
			expectedRes: false,
			expectErr:   false,
		},
		// LookPath error.
		{
			name: "lookpath-error",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{
					returnErr: true,
				},
			},
			expectedRes: false,
			expectErr:   true,
		},
		// networkctl version error
		{
			name: "systemd-version-error",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{
					returnValue: true,
				},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{
						returnErr: true,
					},
				},
			},
			expectedRes: false,
			expectErr:   true,
		},
		// networkctl version not supported.
		{
			name: "systemd-version-not-supported",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{
					returnValue: true,
				},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{
						version: 237,
					},
				},
			},
			expectedRes: false,
			expectErr:   false,
		},
		// networkctl is-active error.
		{
			name: "networkctl-is-active-error",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{
					returnValue: true,
				},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{
						version: 300,
					},
					isActiveErr: true,
				},
			},
			expectedRes: false,
			expectErr:   true,
		},
		// networkctl status error.
		{
			name: "networkctl-status-error",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{
					returnValue: true,
				},
				runnerOpts: systemdRunnerOpts{
					isActiveErr: true,
					versionOpts: systemdVersionOpts{
						version: 300,
					},
					statusOpts: systemdStatusOpts{
						returnErr: true,
					},
				},
			},
			expectedRes: false,
			expectErr:   true,
		},
		// networkctl status no networkctl key.
		{
			name: "networkctl-status-no-key",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{
					returnValue: true,
				},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{
						returnErr: true,
						version:   300,
					},
					statusOpts: systemdStatusOpts{
						returnValue: false,
						hasKey:      false,
					},
				},
			},
			expectedRes: false,
			expectErr:   true,
		},
		// networkctl status interface is unmanaged.
		{
			name: "networkctl-status-unmanaged",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{
					returnValue: true,
				},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{
						version: 300,
					},
					statusOpts: systemdStatusOpts{
						returnValue:   false,
						hasKey:        true,
						configuredKey: "AdministrativeState",
					},
				},
			},
			expectedRes: false,
			expectErr:   false,
		},
		// networkctl status interface is managed. Whole method passes.
		{
			name: "pass",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{
					returnValue: true,
				},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{
						version: 300,
					},
					statusOpts: systemdStatusOpts{
						returnValue:   true,
						hasKey:        true,
						configuredKey: "SetupState",
					},
				},
			},
			expectedRes: true,
			expectErr:   false,
		},
		// networkctl JSON status interface is configuring.
		{
			name: "json-configuring",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{returnValue: true},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{version: 300},
					statusOpts: systemdStatusOpts{
						configuredKey: "SetupState",
						state:         "configuring",
					},
				},
			},
			expectedRes: true,
			expectErr:   false,
		},
		// networkctl JSON status interface is unconfigured.
		{
			name: "json-unconfigured",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{returnValue: true},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{version: 300},
					statusOpts: systemdStatusOpts{
						configuredKey: "SetupState",
						state:         "unconfigured",
					},
				},
			},
			expectedRes: false,
			expectErr:   false,
		},
		// networkctl JSON status interface is pending.
		{
			name: "json-pending",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{returnValue: true},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{version: 300},
					statusOpts: systemdStatusOpts{
						configuredKey: "SetupState",
						state:         "pending",
					},
				},
			},
			expectedRes: false,
			expectErr:   false,
		},
		// networkctl JSON status interface is failed.
		{
			name: "json-failed",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{returnValue: true},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{version: 300},
					statusOpts: systemdStatusOpts{
						configuredKey: "SetupState",
						state:         "failed",
					},
				},
			},
			expectedRes: false,
			expectErr:   false,
		},
		// JSON fails and plain-text fallback reports configured.
		{
			name: "text-fallback-configured",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{returnValue: true},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{version: 300},
					statusOpts: systemdStatusOpts{
						returnErr:  true,
						textOutput: "● 2: iface\n  State: routable (configured)\n",
					},
				},
			},
			expectedRes: true,
			expectErr:   false,
		},
		// JSON fails and plain-text fallback reports configuring.
		{
			name: "text-fallback-configuring",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{returnValue: true},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{version: 300},
					statusOpts: systemdStatusOpts{
						returnErr:  true,
						textOutput: "● 2: iface\n  State: routable (configuring)\n",
					},
				},
			},
			expectedRes: true,
			expectErr:   false,
		},
		// JSON fails and plain-text fallback reports unconfigured.
		{
			name: "text-fallback-unconfigured",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{returnValue: true},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{version: 300},
					statusOpts: systemdStatusOpts{
						returnErr:  true,
						textOutput: "● 2: iface\n  Setup State: unconfigured\n",
					},
				},
			},
			expectedRes: false,
			expectErr:   false,
		},
		// JSON fails and plain-text fallback reports unmanaged.
		{
			name: "text-fallback-unmanaged",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{returnValue: true},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{version: 300},
					statusOpts: systemdStatusOpts{
						returnErr:  true,
						textOutput: "● 2: iface\n  State: off (unmanaged)\n",
					},
				},
			},
			expectedRes: false,
			expectErr:   false,
		},
		// JSON fails and plain-text fallback reports pending.
		{
			name: "text-fallback-pending",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{returnValue: true},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{version: 300},
					statusOpts: systemdStatusOpts{
						returnErr:  true,
						textOutput: "● 2: iface\n  State: no-carrier (pending)\n",
					},
				},
			},
			expectedRes: false,
			expectErr:   false,
		},
		// JSON fails and plain-text fallback reports failed.
		{
			name: "text-fallback-failed",
			opts: systemdTestOpts{
				lookPathOpts: systemdLookPathOpts{returnValue: true},
				runnerOpts: systemdRunnerOpts{
					versionOpts: systemdVersionOpts{version: 300},
					statusOpts: systemdStatusOpts{
						returnErr:  true,
						textOutput: "● 2: iface\n  State: carrier (failed)\n",
					},
				},
			},
			expectedRes: false,
			expectErr:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			systemdTestSetup(t, tc.opts)

			// Mocking a service options with nic configuration and a ethernet
			// interface.
			iface := &ethernet.Interface{
				NameOp: func() string { return "iface" },
			}

			opts := service.NewOptions(nil, []*nic.Configuration{
				&nic.Configuration{
					Interface: iface,
				},
			})

			res, err := mockSystemd.IsManaging(ctx, opts)

			// Check expected errors.
			if err != nil && !tc.expectErr {
				t.Fatalf("err returned when none expected: %v", err)
			}
			if tc.expectErr {
				if err == nil {
					t.Fatalf("no err returned when err expected")
				}
			}

			// Check expected output.
			if res != tc.expectedRes {
				t.Fatalf("incorrect return value. Expected: %v, Actual: %v", tc.expectedRes, res)
			}

			systemdTestTearDown(t)
		})
	}
}

func TestInterfaceConfiguredJSON(t *testing.T) {
	tests := []struct {
		name       string
		jsonOutput string
		want       bool
	}{
		{
			name:       "setup_state_configured",
			jsonOutput: `{"Name": "eth0", "SetupState": "configured"}`,
			want:       true,
		},
		{
			name:       "setup_state_configuring",
			jsonOutput: `{"Name": "eth0", "SetupState": "configuring"}`,
			want:       true,
		},
		{
			name:       "admin_state_configuring",
			jsonOutput: `{"Name": "eth0", "AdministrativeState": "configuring"}`,
			want:       true,
		},
		{
			name:       "state_configured",
			jsonOutput: `{"Name": "eth0", "State": "configured"}`,
			want:       true,
		},
		{
			name:       "setup_state_unconfigured",
			jsonOutput: `{"Name": "eth0", "SetupState": "unconfigured"}`,
			want:       false,
		},
		{
			name:       "setup_state_unmanaged",
			jsonOutput: `{"Name": "eth0", "SetupState": "unmanaged"}`,
			want:       false,
		},
		{
			name:       "setup_state_pending",
			jsonOutput: `{"Name": "eth0", "SetupState": "pending"}`,
			want:       false,
		},
		{
			name:       "setup_state_failed",
			jsonOutput: `{"Name": "eth0", "SetupState": "failed"}`,
			want:       false,
		},
		{
			name:       "non_string_state_value",
			jsonOutput: `{"Name": "eth0", "SetupState": 42}`,
			want:       false,
		},
	}

	mod := DefaultModule()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldRunner := run.Client
			t.Cleanup(func() { run.Client = oldRunner })
			run.Client = &runMock{
				callback: func(_ context.Context, _ run.Options) (*run.Result, error) {
					return &run.Result{Output: tc.jsonOutput}, nil
				},
			}

			got, err := mod.interfaceConfiguredJSON(context.Background(), "eth0")
			if err != nil {
				t.Fatalf("interfaceConfiguredJSON(%q) unexpected error: %v", tc.jsonOutput, err)
			}
			if got != tc.want {
				t.Errorf("interfaceConfiguredJSON(%q) = %v, want %v", tc.jsonOutput, got, tc.want)
			}
		})
	}
}

func TestInterfaceConfiguredJSON_Errors(t *testing.T) {
	tests := []struct {
		name       string
		jsonOutput string
		runErr     error
	}{
		{
			name:   "command_error",
			runErr: &exec.ExitError{},
		},
		{
			name:       "invalid_json",
			jsonOutput: `{invalid`,
		},
		{
			name:       "missing_status_keys",
			jsonOutput: `{"Name": "eth0"}`,
		},
	}

	mod := DefaultModule()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldRunner := run.Client
			t.Cleanup(func() { run.Client = oldRunner })
			run.Client = &runMock{
				callback: func(_ context.Context, _ run.Options) (*run.Result, error) {
					if tc.runErr != nil {
						return nil, tc.runErr
					}
					return &run.Result{Output: tc.jsonOutput}, nil
				},
			}

			got, err := mod.interfaceConfiguredJSON(context.Background(), "eth0")
			if err == nil {
				t.Fatalf("interfaceConfiguredJSON(%q) = (%v, nil), want error", tc.jsonOutput, got)
			}
		})
	}
}

func TestInterfaceConfiguredText(t *testing.T) {
	tests := []struct {
		name       string
		textOutput string
		want       bool
	}{
		{
			name:       "state_routable_configured",
			textOutput: "● 2: eth0\n             Link File: /usr/lib/systemd/network/99-default.link\n                 State: routable (configured)\n          Online state: online\n",
			want:       true,
		},
		{
			name:       "state_routable_configuring",
			textOutput: "● 2: eth0\n                 State: routable (configuring)\n          Online state: online\n",
			want:       true,
		},
		{
			name:       "state_degraded_configuring",
			textOutput: "● 2: eth0\n                 State: degraded (configuring)\n",
			want:       true,
		},
		{
			name:       "setup_state_configuring",
			textOutput: "● 2: eth0\n           SetupState: configuring\n",
			want:       true,
		},
		{
			name:       "admin_state_configured",
			textOutput: "● 2: eth0\n  AdministrativeState: configured\n",
			want:       true,
		},
		{
			name:       "setup_state_unconfigured",
			textOutput: "● 2: eth0\n           Setup State: unconfigured\n",
			want:       false,
		},
		{
			name:       "state_routable_unconfigured",
			textOutput: "● 2: eth0\n                 State: routable (unconfigured)\n",
			want:       false,
		},
		{
			name:       "state_off_unmanaged",
			textOutput: "● 2: eth0\n                 State: off (unmanaged)\n",
			want:       false,
		},
		{
			name:       "state_no_carrier_pending",
			textOutput: "● 2: eth0\n                 State: no-carrier (pending)\n",
			want:       false,
		},
		{
			name:       "state_carrier_failed",
			textOutput: "● 2: eth0\n                 State: carrier (failed)\n",
			want:       false,
		},
	}

	mod := DefaultModule()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldRunner := run.Client
			t.Cleanup(func() { run.Client = oldRunner })
			run.Client = &runMock{
				callback: func(_ context.Context, _ run.Options) (*run.Result, error) {
					return &run.Result{Output: tc.textOutput}, nil
				},
			}

			got, err := mod.interfaceConfiguredText(context.Background(), "eth0")
			if err != nil {
				t.Fatalf("interfaceConfiguredText(%q) unexpected error: %v", tc.textOutput, err)
			}
			if got != tc.want {
				t.Errorf("interfaceConfiguredText(%q) = %v, want %v", tc.textOutput, got, tc.want)
			}
		})
	}
}

func TestInterfaceConfiguredText_Errors(t *testing.T) {
	tests := []struct {
		name       string
		textOutput string
		runErr     error
	}{
		{
			name:   "command_error",
			runErr: &exec.ExitError{},
		},
		{
			name:       "missing_status_keys",
			textOutput: "● 2: eth0\n             Link File: /usr/lib/systemd/network/99-default.link\n          Online state: online\n",
		},
	}

	mod := DefaultModule()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldRunner := run.Client
			t.Cleanup(func() { run.Client = oldRunner })
			run.Client = &runMock{
				callback: func(_ context.Context, _ run.Options) (*run.Result, error) {
					if tc.runErr != nil {
						return nil, tc.runErr
					}
					return &run.Result{Output: tc.textOutput}, nil
				},
			}

			got, err := mod.interfaceConfiguredText(context.Background(), "eth0")
			if err == nil {
				t.Fatalf("interfaceConfiguredText(%q) = (%v, nil), want error", tc.textOutput, got)
			}
		})
	}
}

// TestSystemdNetworkdConfig tests whether config file writing works correctly.
func TestSystemdNetworkdConfig(t *testing.T) {
	tests := []struct {
		// name is the name of the test.
		name string

		// testInterfaces is the list of mock interfaces.
		testInterfaces []string

		// testIpv6Interfaces is the list of mock IPv6 interfaces.
		testIpv6Interfaces []string

		// expectedFiles is the list of expected file names.
		expectedFiles []string

		// expectedDHCP is the list of expected DHCP values.
		expectedDHCP []string
	}{
		{
			name:           "ipv4",
			testInterfaces: []string{"iface0"},
			expectedFiles: []string{
				"1-iface0-google-guest-agent.network",
			},
			expectedDHCP: []string{
				"ipv4",
			},
		},
		{
			name:               "ipv6",
			testInterfaces:     []string{"iface0"},
			testIpv6Interfaces: []string{"iface0"},
			expectedFiles: []string{
				"1-iface0-google-guest-agent.network",
			},
			expectedDHCP: []string{
				"yes",
			},
		},
		{
			name:               "multinic",
			testInterfaces:     []string{"iface0", "iface1"},
			testIpv6Interfaces: []string{"iface1"},
			expectedFiles: []string{
				"1-iface0-google-guest-agent.network",
				"1-iface1-google-guest-agent.network",
			},
			expectedDHCP: []string{
				"ipv4",
				"yes",
			},
		},
	}

	if err := cfg.Load(nil); err != nil {
		t.Fatalf("Failed to load config: %v", err)
	}
	cfg.Retrieve().NetworkInterfaces.ManagePrimaryNIC = true

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			systemdTestSetup(t, systemdTestOpts{})

			var nicConfigs []*nic.Configuration

			for ii, ifaces := range tc.testInterfaces {
				iface := &ethernet.Interface{
					NameOp: func() string { return ifaces },
				}

				nicConfig := &nic.Configuration{
					Interface:    iface,
					SupportsIPv6: tc.expectedDHCP[ii] == "yes",
					Index:        uint32(ii),
				}

				nicConfigs = append(nicConfigs, nicConfig)
			}

			for _, nic := range nicConfigs {
				filePath := mockSystemd.networkFile(nic.Interface.Name())
				if _, err := mockSystemd.writeEthernetConfig(nic, filePath, ethernetConfigOptions{primary: nic.Index == 0, useMTU: true}); err != nil {
					t.Fatalf("writeEthernetConfig(%s) unexpected error: %v", nic.Interface.Name(), err)
				}
			}

			// Check the files.
			files, err := os.ReadDir(mockSystemd.configDir)
			if err != nil {
				t.Fatalf("error reading configuration directory: %v", err)
			}

			for i, file := range files {
				// Ensure the only files are those written by guest agent.
				if !slices.Contains(tc.expectedFiles, file.Name()) {
					t.Fatalf("unexpected file in configuration directory: %v", file.Name())
				}

				// Check contents.
				filePath := path.Join(mockSystemd.configDir, file.Name())
				opts := ini.LoadOptions{
					Loose:                  true,
					Insensitive:            true,
					AllowNonUniqueSections: true,
				}

				config, err := ini.LoadSources(opts, filePath)
				if err != nil {
					t.Fatalf("error loading config file: %v", err)
				}
				t.Logf("Config sections: %v", config.SectionStrings())

				sections := new(testNetworkdConfig)
				if err := config.MapTo(sections); err != nil {
					t.Fatalf("error parsing config ini: %v", err)
				}

				// Check that the file matches the interface.
				if sections.Match.Name != tc.testInterfaces[i] {
					t.Errorf(`%s does not have correct match.
						Expected: %s
						Actual: %s`, file.Name(), tc.testInterfaces[i], sections.Match.Name)
				}

				// Make sure the DHCP section is set correctly.
				if sections.Network.DHCP != tc.expectedDHCP[i] {
					t.Errorf(`%s has incorrect DHCP value.
						Expected: %s
						Actual: %s`, file.Name(), tc.expectedDHCP[i], sections.Network.DHCP)
				}

				// Verify [DHCPv4] UseMTU and route settings.
				wantDHCPv4 := &networkdDHCPConfig{
					UseMTU: boolPtr(true),
				}
				if i != 0 {
					if sections.Network.DNSDefaultRoute {
						t.Errorf("writeEthernetConfig(%s) DNSDefaultRoute = true, want false", file.Name())
					}
					wantDHCPv4.RoutesToDNS = boolPtr(false)
					wantDHCPv4.RoutesToNTP = boolPtr(false)
				}
				if diff := cmp.Diff(wantDHCPv4, sections.DHCPv4); diff != "" {
					t.Errorf("writeEthernetConfig(%s) DHCPv4 diff (-want +got):\n%s", file.Name(), diff)
				}
			}
			// Cleanup.
			systemdTestTearDown(t)
		})
	}
}

func TestSetup(t *testing.T) {
	if err := cfg.Load(nil); err != nil {
		t.Fatalf("Failed to load config: %v", err)
	}

	var mod *Module

	type testOptions struct {
		createConfigDir bool
	}

	iface := &ethernet.Interface{
		NameOp: func() string { return "iface" },
	}

	vlanOptions := service.NewOptions(nil, []*nic.Configuration{
		&nic.Configuration{
			Interface: iface,
			VlanInterfaces: []*ethernet.VlanInterface{
				&ethernet.VlanInterface{
					Parent: iface,
					MTU:    1500,
					Vlan:   1,
				},
			},
			Index: 1,
		},
	})

	tests := []struct {
		name        string
		opts        *service.Options
		testOptions testOptions
		runCallback func(context.Context, run.Options) (*run.Result, error)
		wantErr     bool
		wantWaitErr bool // If we expect an error when waiting for DHCP leases.
		writeFile   bool
		noReload    bool
	}{
		{
			name:    "empty-success",
			opts:    &service.Options{},
			wantErr: false,
		},
		{
			name: "fail-with-vlan",
			opts: vlanOptions,
			testOptions: testOptions{
				createConfigDir: true,
			},
			wantErr: true,
		},
		{
			name: "no-config-dir",
			opts: service.NewOptions(nil, []*nic.Configuration{
				&nic.Configuration{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "iface" },
					},
					Index: 1,
				},
			}),
			wantErr: true,
		},
		{
			name: "fail-to-reload-networkctl",
			opts: service.NewOptions(nil, []*nic.Configuration{
				&nic.Configuration{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "iface" },
					},
					Index: 1,
				},
			}),
			testOptions: testOptions{
				createConfigDir: true,
			},
			wantErr: true,
		},
		{
			name: "success-no-reload",
			opts: service.NewOptions(nil, []*nic.Configuration{
				&nic.Configuration{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "iface" },
					},
					Index: 1,
				},
			}),
			testOptions: testOptions{
				createConfigDir: true,
			},
			runCallback: func(ctx context.Context, opts run.Options) (*run.Result, error) {
				return &run.Result{}, nil
			},
			wantErr:   false,
			writeFile: true,
			noReload:  true,
		},
		{
			name: "success-reload",
			opts: service.NewOptions(nil, []*nic.Configuration{
				&nic.Configuration{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "iface" },
					},
					Index: 1,
				},
				&nic.Configuration{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "iface2" },
					},
					Index: 2,
				},
			}),
			testOptions: testOptions{
				createConfigDir: true,
			},
			runCallback: func(ctx context.Context, opts run.Options) (*run.Result, error) {
				if opts.Name == "networkctl" && opts.Args[0] == "reload" {
					go func() {
						time.Sleep(500 * time.Millisecond)
						if err := os.WriteFile(filepath.Join(mod.dhcpLeasesDir, "2"), []byte("test"), 0644); err != nil {
							t.Errorf("failed to write file: %v", err)
						}
						if err := os.WriteFile(filepath.Join(mod.dhcpLeasesDir, "3"), []byte("test"), 0644); err != nil {
							t.Errorf("failed to write file: %v", err)
						}
					}()
				}
				return &run.Result{}, nil
			},
			wantErr:   false,
			writeFile: false,
			noReload:  false,
		},
		{
			name: "success-reload-timeout",
			opts: service.NewOptions(nil, []*nic.Configuration{
				&nic.Configuration{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "iface" },
					},
					Index: 1,
				},
			}),
			testOptions: testOptions{
				createConfigDir: true,
			},
			runCallback: func(ctx context.Context, opts run.Options) (*run.Result, error) {
				return &run.Result{}, nil
			},
			wantErr:     false,
			wantWaitErr: true,
			writeFile:   false,
			noReload:    false,
		},
		{
			name: "success-reload-secondary-no-lease",
			opts: service.NewOptions(nil, []*nic.Configuration{
				&nic.Configuration{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "iface" },
					},
					Index: 1,
				},
				&nic.Configuration{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "iface2" },
					},
					Index: 2,
				},
			}),
			testOptions: testOptions{
				createConfigDir: true,
			},
			runCallback: func(ctx context.Context, opts run.Options) (*run.Result, error) {
				if opts.Name == "networkctl" && opts.Args[0] == "reload" {
					go func() {
						time.Sleep(500 * time.Millisecond)
						file := filepath.Join(mod.dhcpLeasesDir, "2")
						if err := os.WriteFile(file, []byte("test"), 0644); err != nil {
							t.Errorf("failed to write file: %v", err)
						}
					}()
				}
				return &run.Result{}, nil
			},
			wantErr:     false,
			wantWaitErr: true,
			writeFile:   false,
			noReload:    false,
		},
	}

	ctx := context.Background()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configDir := filepath.Join(t.TempDir(), "systemd", "network")

			mod = &Module{
				configDir:          configDir,
				dhcpLeasesDir:      filepath.Join(configDir, "dhcp", "leases"),
				networkCtlKeys:     []string{"AdministrativeState", "SetupState"},
				priority:           defaultSystemdNetworkdPriority,
				deprecatedPriority: deprecatedPriority,
				dhcpTimeout:        time.Second,
			}

			if tc.testOptions.createConfigDir {
				if err := os.MkdirAll(mod.configDir, 0755); err != nil {
					t.Fatalf("failed to create mock network config directory: %v", err)
				}
			}

			if err := os.MkdirAll(mod.dhcpLeasesDir, 0755); err != nil {
				t.Fatalf("failed to create mock DHCP leases directory: %v", err)
			}

			// Setup mock runner if a callback is provided.
			var mockRunner *runMock
			if tc.runCallback != nil {
				oldRunner := run.Client
				mockRunner = &runMock{
					callback: tc.runCallback,
				}
				run.Client = mockRunner
				t.Cleanup(func() {
					run.Client = oldRunner
				})
			}

			if tc.writeFile {
				configPath := mod.networkFile("iface")
				configData := networkdConfig{
					Match: networkdMatchConfig{
						Name: "iface",
					},
					Network: networkdNetworkConfig{
						DHCP:            "ipv4",
						DNSDefaultRoute: false,
					},
					DHCPv4: &networkdDHCPConfig{
						RoutesToDNS: boolPtr(false),
						RoutesToNTP: boolPtr(false),
						UseMTU:      boolPtr(true),
					},
				}
				if _, err := configData.write(configPath); err != nil {
					t.Fatalf("failed to write file: %v", err)
				}
			}

			err := mod.Setup(ctx, tc.opts, false)
			if (err == nil) == tc.wantErr {
				t.Errorf("Setup() = %v, want %v", err, tc.wantErr)
			}

			if (mod.dhcpWaitErr == nil) == tc.wantWaitErr {
				t.Errorf("Setup() = dhcp wait error: %v, want error? %v", mod.dhcpWaitErr, tc.wantWaitErr)
			}

			// Only time commands are run are for reloads.
			if mockRunner != nil && tc.noReload != (len(mockRunner.seenOpts) == 0) {
				t.Errorf("Setup() called commands %d times, want %t\nCommands: %+v", len(mockRunner.seenOpts), tc.noReload, mockRunner.seenOpts)
			}
		})
	}
}

func TestRollbackNetwork(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantErr bool
		want    bool
	}{
		{
			name:    "no-such-file",
			want:    false,
			wantErr: false,
		},
		{
			name:    "invalid-data",
			data:    "invalid data",
			want:    true,
			wantErr: false,
		},
		{
			name:    "success",
			data:    "key = value",
			want:    true,
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "systemd", "network", tc.name+".network")

			if tc.data != "" {
				if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
					t.Fatalf("failed to create mock network config directory: %v", err)
				}

				if err := os.WriteFile(file, []byte(tc.data), 0644); err != nil {
					t.Fatalf("failed to write file: %v", err)
				}
			}

			want, err := rollbackConfiguration(file)
			if (err == nil) == tc.wantErr {
				t.Errorf("rollbackNetwork() = %v, want error? %v", err, tc.wantErr)
			}

			if want != tc.want {
				t.Errorf("rollbackNetwork() = %v, want %v", want, tc.want)
			}
		})
	}
}

func TestRollback(t *testing.T) {
	tests := []struct {
		name    string
		reload  bool
		opts    *service.Options
		data    string
		wantErr bool
	}{
		{
			name:    "success-empty",
			opts:    &service.Options{},
			wantErr: false,
		},
		{
			name: "success-no-files-removed",
			opts: service.NewOptions(nil, []*nic.Configuration{
				&nic.Configuration{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "iface" },
					},
				},
			}),
			wantErr: false,
		},
		{
			name:   "success-remove-file",
			reload: true,
			opts: service.NewOptions(nil, []*nic.Configuration{
				&nic.Configuration{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "iface" },
					},
					Index: 1,
				},
			}),
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configDir := filepath.Join(t.TempDir(), "systemd", "network")

			mod := &Module{
				configDir:          configDir,
				dhcpLeasesDir:      filepath.Join(t.TempDir(), "dhcp", "leases"),
				networkCtlKeys:     []string{"AdministrativeState", "SetupState"},
				priority:           defaultSystemdNetworkdPriority,
				deprecatedPriority: deprecatedPriority,
			}

			// Create a mock DHCP leases directory with a file to prevent unnecessary waits.
			if err := os.MkdirAll(mod.dhcpLeasesDir, 0755); err != nil {
				t.Fatalf("failed to create mock DHCP leases directory: %v", err)
			}
			if err := os.WriteFile(filepath.Join(mod.dhcpLeasesDir, "2"), []byte("test"), 0644); err != nil {
				t.Fatalf("failed to write file: %v", err)
			}

			if tc.data != "" {
				nic := tc.opts.NICConfigs()[0]
				networkFile := mod.networkFile(nic.Interface.NameOp())
				deprecatedNetworkFile := mod.deprecatedNetworkFile(nic.Interface.NameOp())

				for _, file := range []string{networkFile, deprecatedNetworkFile} {
					if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
						t.Fatalf("failed to create mock network config directory: %v", err)
					}

					if err := os.WriteFile(file, []byte(tc.data), 0644); err != nil {
						t.Fatalf("failed to write file: %v", err)
					}
				}
			}

			_, err := mod.Rollback(context.Background(), tc.opts, !tc.reload)
			if (err == nil) == tc.wantErr {
				t.Errorf("Rollback() = %v, want error? %v", err, tc.wantErr)
			}
		})
	}
}

func TestVlanSetup(t *testing.T) {
	iface := &ethernet.Interface{
		NameOp: func() string { return "iface" },
	}

	vic := &ethernet.VlanInterface{
		Parent: iface,
		MTU:    1500,
		Vlan:   1,
	}

	configDir := filepath.Join(t.TempDir(), "systemd", "network")

	mod := &Module{
		configDir:          configDir,
		networkCtlKeys:     []string{"AdministrativeState", "SetupState"},
		priority:           defaultSystemdNetworkdPriority,
		deprecatedPriority: deprecatedPriority,
	}

	if err := os.MkdirAll(filepath.Dir(configDir), 0755); err != nil {
		t.Fatalf("failed to create mock network config directory: %v", err)
	}

	// Write a file as the configuration directory so we can fail to os.ReadDir().
	if err := os.WriteFile(configDir, []byte("test"), 0644); err != nil {
		t.Fatalf("failed to write file: %v", err)
	}

	// Cleanup should fail due to os.ReadDir() failing.
	cleanedUp, err := mod.cleanupVlanConfigs(nil)
	if err != nil {
		t.Errorf("cleanupVlanConfigs() = nil, want error")
	}

	if cleanedUp {
		t.Errorf("cleanupVlanConfigs() = true, want false")
	}

	if err := os.Remove(configDir); err != nil {
		t.Fatalf("failed to remove file: %v", err)
	}

	if err := os.MkdirAll(configDir, 0755); err != nil {
		t.Fatalf("failed to create mock network config directory: %v", err)
	}

	// Second run with os.ReadDir() succeeding.
	if _, err := mod.writeVlanConfig(vic); err != nil {
		t.Fatalf("failed to write vlan config: %v", err)
	}

	// A pre-existing directory should not be deleted.
	existingDir := filepath.Join(configDir, "pre-existing-dir")
	if err := os.MkdirAll(existingDir, 0755); err != nil {
		t.Fatalf("failed to create mock network config directory: %v", err)
	}

	invalidNetworkFile := strings.Replace(mod.networkFile(vic.InterfaceName()), "google-guest-agent", "xxx", 1)
	if err := os.MkdirAll(filepath.Dir(invalidNetworkFile), 0755); err != nil {
		t.Fatalf("failed to create mock network config directory: %v", err)
	}

	if err := os.WriteFile(invalidNetworkFile, []byte("test"), 0644); err != nil {
		t.Fatalf("failed to write file: %v", err)
	}

	invalidNetdevFile := strings.Replace(mod.netdevFile(vic.InterfaceName()), "google-guest-agent", "xxxx", 1)
	if err := os.WriteFile(invalidNetdevFile, []byte("test"), 0644); err != nil {
		t.Fatalf("failed to write file: %v", err)
	}

	if !file.Exists(mod.netdevFile(vic.InterfaceName()), file.TypeFile) {
		t.Errorf("vlan .netdev config file %s does not exist", mod.networkFile(vic.InterfaceName()))
	}

	cleanedUp, err = mod.cleanupVlanConfigs(nil)
	if err != nil {
		t.Fatalf("failed to cleanup vlan configs: %v", err)
	}

	if !cleanedUp {
		t.Errorf("vlan configs were not cleaned up")
	}

	if file.Exists(mod.networkFile(vic.InterfaceName()), file.TypeFile) {
		t.Errorf("vlan .network config file %s was not cleaned up", mod.networkFile(vic.InterfaceName()))
	}

	if file.Exists(mod.netdevFile(vic.InterfaceName()), file.TypeFile) {
		t.Errorf("vlan .netdev config file %s was not cleaned up", mod.netdevFile(vic.InterfaceName()))
	}

	if !file.Exists(invalidNetworkFile, file.TypeFile) {
		t.Errorf("invalid .network config file %s was deleted", invalidNetworkFile)
	}

	if !file.Exists(invalidNetdevFile, file.TypeFile) {
		t.Errorf("invalid .netdev config file %s was deleted", invalidNetdevFile)
	}

	if !file.Exists(existingDir, file.TypeDir) {
		t.Errorf("existing directory %s was deleted", existingDir)
	}
}

func TestSetup_UpgradesLegacyConfigWithoutUseMTU(t *testing.T) {
	if err := cfg.Load(nil); err != nil {
		t.Fatalf("cfg.Load(nil) unexpected error: %v", err)
	}

	configDir := filepath.Join(t.TempDir(), "systemd", "network")
	if err := os.MkdirAll(configDir, 0755); err != nil {
		t.Fatalf("os.MkdirAll(%q) unexpected error: %v", configDir, err)
	}

	mod := &Module{
		configDir:          configDir,
		dhcpLeasesDir:      filepath.Join(configDir, "nonexistent-leases"),
		networkCtlKeys:     DefaultNetworkCtlKeys,
		priority:           defaultSystemdNetworkdPriority,
		deprecatedPriority: deprecatedPriority,
		dhcpTimeout:        time.Second,
	}

	// Simulate an existing secondary NIC config written before UseMTU was added.
	configPath := mod.networkFile("gpu0rdma0")
	legacyCfg := `[Match]
Name = gpu0rdma0

[Network]
DHCP            = ipv4
DNSDefaultRoute = false

[DHCPv4]
RoutesToDNS = false
RoutesToNTP = false
`
	if err := os.WriteFile(configPath, []byte(legacyCfg), 0644); err != nil {
		t.Fatalf("os.WriteFile(%q) unexpected error: %v", configPath, err)
	}

	oldRunner := run.Client
	mockRunner := &runMock{
		callback: func(context.Context, run.Options) (*run.Result, error) {
			return &run.Result{}, nil
		},
	}
	run.Client = mockRunner
	t.Cleanup(func() { run.Client = oldRunner })

	opts := service.NewOptions(nil, []*nic.Configuration{
		{
			Interface: &ethernet.Interface{
				NameOp: func() string { return "gpu0rdma0" },
			},
			Index: 1,
		},
	})

	if err := mod.Setup(t.Context(), opts, false); err != nil {
		t.Fatalf("Setup() unexpected error: %v", err)
	}
	if len(mockRunner.seenOpts) != 1 || mockRunner.seenOpts[0].Name != "networkctl" {
		t.Fatalf("Setup() commands = %+v, want 1 networkctl reload", mockRunner.seenOpts)
	}

	parsed := new(testNetworkdConfig)
	if err := ini.MapTo(parsed, configPath); err != nil {
		t.Fatalf("ini.MapTo(%q) unexpected error: %v", configPath, err)
	}
	wantDHCPv4 := &networkdDHCPConfig{
		RoutesToDNS: boolPtr(false),
		RoutesToNTP: boolPtr(false),
		UseMTU:      boolPtr(true),
	}
	if diff := cmp.Diff(wantDHCPv4, parsed.DHCPv4); diff != "" {
		t.Errorf("Setup(gpu0rdma0) DHCPv4 diff (-want +got):\n%s", diff)
	}

	// Second Setup() should be a no-op with no reload.
	mockRunner.seenOpts = nil
	if err := mod.Setup(t.Context(), opts, false); err != nil {
		t.Fatalf("second Setup() unexpected error: %v", err)
	}
	if len(mockRunner.seenOpts) != 0 {
		t.Errorf("second Setup() commands = %+v, want 0 (idempotent)", mockRunner.seenOpts)
	}
}

func TestWriteDropins(t *testing.T) {
	if err := cfg.Load(nil); err != nil {
		t.Fatalf("cfg.Load(nil) unexpected error: %v", err)
	}
	oldManagePrimary := cfg.Retrieve().NetworkInterfaces.ManagePrimaryNIC
	cfg.Retrieve().NetworkInterfaces.ManagePrimaryNIC = true
	t.Cleanup(func() {
		cfg.Retrieve().NetworkInterfaces.ManagePrimaryNIC = oldManagePrimary
	})

	tests := []struct {
		name       string
		opts       *service.Options
		wantErr    bool
		wantFiles  []string
		wantDHCPv4 map[string]*networkdDHCPConfig
	}{
		{
			name:    "empty_success",
			opts:    &service.Options{},
			wantErr: false,
		},
		{
			name: "primary_and_secondary_omit_use_mtu",
			opts: service.NewOptions(nil, []*nic.Configuration{
				{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "eth0" },
					},
					Index: 0,
				},
				{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "eth1" },
					},
					Index: 1,
				},
			}),
			wantErr:   false,
			wantFiles: []string{"eth0", "eth1"},
			wantDHCPv4: map[string]*networkdDHCPConfig{
				"eth0": nil,
				"eth1": {
					RoutesToDNS: boolPtr(false),
					RoutesToNTP: boolPtr(false),
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dropinDir := filepath.Join(t.TempDir(), "systemd", "network", "dropins")
			if err := os.MkdirAll(dropinDir, 0755); err != nil {
				t.Fatalf("failed to create mock network config directory: %v", err)
			}

			configDir := filepath.Join(t.TempDir(), "systemd", "network")
			if err := os.MkdirAll(configDir, 0755); err != nil {
				t.Fatalf("failed to create mock network config directory: %v", err)
			}

			mod := &Module{
				dropinDir:          dropinDir,
				configDir:          configDir,
				priority:           defaultSystemdNetworkdPriority,
				deprecatedPriority: deprecatedPriority,
			}

			changed, err := mod.WriteDropins(tc.opts.NICConfigs(), "default-prefix")
			if (err == nil) == tc.wantErr {
				t.Fatalf("WriteDropins() = %v, want error? %v", err, tc.wantErr)
			}
			if len(tc.wantFiles) > 0 && !changed {
				t.Errorf("first WriteDropins() changed = false, want true")
			}

			for _, iface := range tc.wantFiles {
				fPath := mod.dropinFile("default-prefix", iface)
				parsed := new(testNetworkdConfig)
				if err := ini.MapTo(parsed, fPath); err != nil {
					t.Fatalf("ini.MapTo(%q) unexpected error: %v", fPath, err)
				}
				if diff := cmp.Diff(tc.wantDHCPv4[iface], parsed.DHCPv4); diff != "" {
					t.Errorf("WriteDropins(%s) DHCPv4 diff (-want +got):\n%s", iface, diff)
				}
			}

			// Second call must be idempotent.
			changed, err = mod.WriteDropins(tc.opts.NICConfigs(), "default-prefix")
			if err != nil {
				t.Fatalf("second WriteDropins() unexpected error: %v", err)
			}
			if changed {
				t.Errorf("second WriteDropins() changed = true, want false")
			}
		})
	}
}

func TestRollbackDropins(t *testing.T) {
	tests := []struct {
		name    string
		opts    *service.Options
		data    string
		wantErr bool
	}{
		{
			name:    "empty-success",
			opts:    &service.Options{},
			wantErr: false,
		},
		{
			name: "fail-no-file",
			opts: service.NewOptions(nil, []*nic.Configuration{
				&nic.Configuration{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "iface" },
					},
				},
			}),
			wantErr: false,
		},
		{
			name: "success",
			opts: service.NewOptions(nil, []*nic.Configuration{
				&nic.Configuration{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "iface" },
					},
				},
			}),
			data:    "key = value",
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dropinDir := filepath.Join(t.TempDir(), "systemd", "network", "dropins")

			mod := &Module{
				dropinDir:          dropinDir,
				priority:           defaultSystemdNetworkdPriority,
				deprecatedPriority: deprecatedPriority,
			}

			filePrefix := "default-prefix"
			if tc.data != "" {
				filePath := mod.dropinFile(filePrefix, fmt.Sprintf("a-%s", tc.opts.NICConfigs()[0].Interface.Name()))

				if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
					t.Fatalf("failed to create mock network config directory: %v", err)
				}

				if err := os.WriteFile(filePath, []byte(tc.data), 0644); err != nil {
					t.Fatalf("failed to write file: %v", err)
				}
			}

			err := mod.RollbackDropins(tc.opts.NICConfigs(), "default-prefix", false)
			if (err == nil) == tc.wantErr {
				t.Errorf("WriteDropins() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
