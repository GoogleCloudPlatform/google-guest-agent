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

package network

import (
	"context"
	"fmt"
	"net"
	"time"

	"github.com/GoogleCloudPlatform/galog"
	"github.com/GoogleCloudPlatform/google-guest-agent/cmd/core_plugin/network/dhclient"
	"github.com/GoogleCloudPlatform/google-guest-agent/cmd/core_plugin/network/netplan"
	"github.com/GoogleCloudPlatform/google-guest-agent/cmd/core_plugin/network/networkd"
	"github.com/GoogleCloudPlatform/google-guest-agent/cmd/core_plugin/network/nm"
	"github.com/GoogleCloudPlatform/google-guest-agent/cmd/core_plugin/network/wicked"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/cfg"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/nic"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/route"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/service"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/run"
)

var (
	// defaultLinuxManagers is the list of the linux network managers.
	defaultLinuxManagers = []*service.Handle{
		netplan.NewService(),
		nm.NewService(),
		networkd.NewService(),
		wicked.NewService(),
		dhclient.NewService(),
	}

	// routeSetup is the function that sets up the routes.
	routeSetup = route.Setup
)

// managerSetup sets up the network interfaces for linux.
func managerSetup(ctx context.Context, nics []*nic.Configuration, networkChanged networkChanged) error {
	galog.Infof("Running linux network management module setup.")
	opts := service.NewOptions(defaultLinuxManagers, nics)

	if networkChanged.networkInterfaces && cfg.Retrieve().NetworkInterfaces.Setup {
		if err := runManagerSetup(ctx, opts); err != nil {
			return fmt.Errorf("failed to setup network configuration: %w", err)
		}
	}

	// Attempt to setup the routes.
	if err := routeSetup(ctx, opts); err != nil {
		return fmt.Errorf("failed to setup routes: %w", err)
	}

	galog.Infof("Finished linux network management module setup.")
	return nil
}

// runManagerSetup runs the actual linux network manager setup steps, it
// controls the configuration flow.
func runManagerSetup(ctx context.Context, opts *service.Options) error {
	managers, ok := opts.Data().([]*service.Handle)
	if !ok {
		return fmt.Errorf("failed get linux managers implementation list")
	}

	if len(opts.FilteredNICConfigs()) == 0 {
		galog.Infof("Skipping network setup - no NICs to configure.")
		return nil
	}

	active, err := activeManager(ctx, managers, opts)
	if err != nil {
		return fmt.Errorf("failed to get active manager: %w", err)
	}

	// Configure the active manager.
	if active.Configure != nil {
		galog.Debugf("Running pre-setup configuration for active manager %v", active.ID)
		if err := active.Configure(ctx); err != nil {
			return fmt.Errorf("failed to configure active manager(%q): %w", active.ID, err)
		}
	} else {
		galog.Debugf("Active manager(%q) has nothing to configure.", active.ID)
	}

	// Attempt to rollback the configuration of all the managers except the active
	// one. As it's a non-fatal error we log it and proceed with the setup.
	rolledBack, reloadRequired, err := rollback(ctx, managers, active.ID, opts)
	if err != nil {
		galog.Warnf("Failed to rollback network configuration: %v.", err)
	}
	galog.Infof("Rolled back network configuration for %v.", rolledBack)

	// Attempt to setup the network configuration for the active manager. If a
	// non-active manager rolled back state (e.g. dhclient released a lease), the
	// active manager is forced to reload its configuration regardless of whether
	// its configuration files changed.
	if err := active.Setup(ctx, opts, reloadRequired); err != nil {
		return fmt.Errorf("failed to setup network configuration(%q): %w", active.ID, err)
	}

	go func() {
		// Setup might not have finished when we log and collect this information. Adding this
		// temporary sleep for debugging purposes to make sure we have up-to-date information.
		time.Sleep(2 * time.Second)
		logInterfaceState(ctx)
	}()

	return nil
}

// activeManager returns the active network manager service. If it the
// implementation fail to check itself or if no manager is managing the network
// interfaces, an error is returned.
func activeManager(ctx context.Context, managers []*service.Handle, opts *service.Options) (*service.Handle, error) {
	galog.Debugf("Checking for active network manager service.")

	for _, manager := range managers {
		managing, err := manager.IsManaging(ctx, opts)
		if err != nil {
			galog.Warnf("Failed to check if manager is active(%q): %v.", manager.ID, err)
			continue
		}

		if managing {
			galog.Debugf("Found active network manager service: %q", manager.ID)
			return manager, nil
		}
	}

	return nil, fmt.Errorf("no linux network management service module found")
}

// rollback rolls back the changes created in Setup for all the network managers
// except the one provided with skip argument. It returns the list of managers
// that were rolled back and whether a non-active manager actually rolled back
// state, which requires the active manager to reload regardless of its config
// diff.
func rollback(ctx context.Context, managers []*service.Handle, skipID string, opts *service.Options) ([]string, bool, error) {
	galog.Debugf("Rolling back network configuration for all the linux network management service modules")

	var rolledBack []string
	var reloadRequired bool
	for _, manager := range managers {
		active := manager.ID == skipID
		galog.V(1).Debugf("Rolling back network configuration for %q.", manager.ID)
		// Rollback network configurations for the manager. Avoid reloading the
		// active manager as we'll need to reload it anyway after the setup.
		changed, err := manager.Rollback(ctx, opts, active)
		if err != nil {
			galog.Debugf("failed to rollback network configuration(%q): %v", manager.ID, err)
		} else {
			galog.V(1).Debugf("Successfully rolled back network configuration for %q.", manager.ID)
		}

		// If a non-active manager rolled back state, the active manager must
		// reload its configuration regardless of its config diff to restore it.
		if changed && !active {
			reloadRequired = true
		}

		rolledBack = append(rolledBack, manager.ID)
	}

	return rolledBack, reloadRequired, nil
}

// logInterfaceState logs the interface state and routes for all the network
// interfaces.
func logInterfaceState(ctx context.Context) {
	ifaces, err := net.Interfaces()
	if err != nil {
		galog.Warnf("Failed to get network interfaces: %v.", err)
		return
	}

	// Log the interface state.
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			galog.Warnf("Failed to get addresses for interface %q: %v.", iface.Name, err)
			continue
		}
		galog.Infof("Interface(%s) - State: %+v, Addrs: %+v", iface.Name, iface, addrs)
	}

	// Log the routes.
	res, err := run.WithContext(ctx, run.Options{
		OutputType: run.OutputStdout,
		Name:       "ip",
		Args:       []string{"route", "list", "table", "local"},
	})
	if err != nil {
		galog.Warnf("Failed to get routes: %v.", err)
		return
	}
	galog.Infof("Local Routes: %s", res.Output)
}

// routeChanged returns true if the route metadata has changed, or if the routes
// present on the system have changed from what is expected based on the network
// interfaces configuration.
func (mod *module) routeChanged(ctx context.Context, nicConfigs []*nic.Configuration) bool {
	for _, nic := range nicConfigs {
		if nic.Invalid || nic.Interface == nil {
			continue
		}
		wantedRoutes := nic.ExtraAddresses.MergedMap()

		missing, err := route.MissingRoutes(ctx, nic.Interface.Name(), wantedRoutes)
		if err != nil {
			galog.V(2).Debugf("Failed to get missing routes for interface %q: %v", nic.Interface.Name(), err)
			continue
		}
		if len(missing) > 0 {
			return true
		}

		extra, err := route.ExtraRoutes(ctx, nic.Interface.Name(), wantedRoutes)
		if err != nil {
			galog.V(2).Debugf("Failed to get extra routes for interface %q: %v", nic.Interface.Name(), err)
			continue
		}
		if len(extra) > 0 {
			return true
		}
	}
	return false
}
