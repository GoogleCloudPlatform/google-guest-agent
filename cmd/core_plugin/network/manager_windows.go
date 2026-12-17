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

//go:build windows

package network

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"strings"

	"github.com/GoogleCloudPlatform/galog"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/address"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/ethernet"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/nic"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/reg"
	"golang.org/x/sys/windows/registry"
)

const (
	// registryAddressKey is the registry key that contains the list of IP
	// addresses that are managed by the guest agent.
	registryAddressKey = reg.GCEKeyBase + `\ForwardedIps`
)

var (
	addUnicastIP        = addUnicastIPAddress
	deleteUnicastIP     = deleteUnicastIPAddress
	readRegistryMulti   = reg.ReadMultiString
	writeRegistryMulti  = reg.WriteMultiString
	deleteRegistryValue = reg.DeleteValue
)

// managerSetup is the windows entry point for the network management.
func managerSetup(_ context.Context, nics []*nic.Configuration, _ networkChanged) error {
	var errs []error
	for _, nicConfig := range nics {
		if err := nicSetup(nicConfig); err != nil {
			errs = append(errs, fmt.Errorf("setting up NIC %d: %w", nicConfig.Index, err))
		}
	}
	return errors.Join(errs...)
}

// routeChanged returns true if any valid NIC's unicast addresses or registry
// state have drifted from the expected forwarded or target-instance IPs, or if
// reading current NIC state fails so the next setup attempt can retry.
func (mod *module) routeChanged(_ context.Context, nicConfigs []*nic.Configuration) bool {
	for _, nic := range nicConfigs {
		if nic == nil || nic.Invalid || nic.Interface == nil || nic.ExtraAddresses == nil {
			continue
		}

		// Exclude IPAliases: Windows does not configure alias ranges as unicast
		// NIC addresses.
		extra := nic.ExtraAddresses
		wantedIPs := address.MergeIPAddressMap(extra.ForwardedIPs, extra.TargetInstanceIPs)

		state, err := nicCurrentState(nic.Interface, nic.MacAddr)
		if err != nil {
			galog.Debugf("Failed to get current state for NIC %s, assuming drift: %v", nic.MacAddr, err)
			return true
		}

		if len(state.newAddresses(wantedIPs)) > 0 || len(state.unwantedAddresses(wantedIPs)) > 0 || len(state.registryRecordedAddrs) != len(wantedIPs) {
			return true
		}
	}
	return false
}

// nicSetup performs the setup of a single NIC.
func nicSetup(nicConfig *nic.Configuration) error {
	if nicConfig == nil || nicConfig.Invalid || nicConfig.ExtraAddresses == nil {
		return nil
	}
	if nicConfig.Interface == nil {
		galog.Debugf("Skipping NIC setup for NIC %d: interface is nil", nicConfig.Index)
		return nil
	}

	extra := nicConfig.ExtraAddresses

	// These are the IP addresses that we want to be present on the NIC. We'll
	// filter out addresses that are already present and only add the delta ones.
	//
	// Note: Not considering IPaliases as it's not supported on Windows.
	wantedIPs := address.MergeIPAddressMap(extra.ForwardedIPs, extra.TargetInstanceIPs)

	iface := nicConfig.Interface
	macAddr := nicConfig.MacAddr

	// Read the underlying OS's current NIC's state.
	currentState, err := nicCurrentState(iface, macAddr)
	if err != nil {
		return fmt.Errorf("failed to get current state for NIC %s: %w", macAddr, err)
	}

	// Clone the registry map so that we can update it with the new state,
	// removing entries that are no longer present and adding new ones.
	registryMap := maps.Clone(currentState.registryRecordedAddrs)
	if registryMap == nil {
		registryMap = make(address.IPAddressMap)
	}

	registryDirty := false
	// Track all wanted IPs that are already bound on the NIC so a retry after a
	// partial failure does not drop previously added VIPs from the registry.
	for k, v := range wantedIPs {
		if currentState.hasPresentAddr(v) {
			if _, recorded := currentState.registryRecordedAddrs[k]; !recorded {
				registryDirty = true
			}
			registryMap[k] = v
		}
	}

	var errs []error

	// Add new & unknown addresses to the NIC, continuing past individual
	// failures so one bad VIP does not block healthy siblings or removals.
	addMe := currentState.newAddresses(wantedIPs)

	if len(addMe) > 0 {
		galog.Infof("Adding address(es) %q to NIC [%d] %s", addMe.FormatIPs(), nicConfig.Index, macAddr)
	}

	for k, v := range addMe {
		if err := addUnicastIP(v, uint32(nicConfig.Interface.DeviceIndex())); err != nil {
			errs = append(errs, fmt.Errorf("adding address %s to NIC %s: %w", k, macAddr, err))
			continue
		}
		registryMap[k] = v
		registryDirty = true
	}

	// Remove addresses that are no longer of interest.
	removeMe := currentState.unwantedAddresses(wantedIPs)

	if len(removeMe) > 0 {
		galog.Infof("Removing address(es) %q from NIC [%d] %s", removeMe.FormatIPs(), nicConfig.Index, macAddr)
	}

	for k, v := range removeMe {
		// Only delete from the OS if the IP is actually bound; otherwise clear the
		// stale registry entry so a previously wiped IP does not error-loop.
		if currentState.hasPresentAddr(v) {
			if err := deleteUnicastIP(v, uint32(nicConfig.Interface.DeviceIndex())); err != nil {
				errs = append(errs, fmt.Errorf("removing address %s from NIC %s: %w", k, macAddr, err))
				continue
			}
		} else {
			galog.Debugf("Address %s already absent from NIC [%d] %s; removing stale registry entry", k, nicConfig.Index, macAddr)
		}
		delete(registryMap, k)
		registryDirty = true
	}

	// Consolidate the addresses state in the registry once after all add/remove
	// attempts whenever setup succeeded or registry state changed.
	if len(errs) == 0 || registryDirty {
		if err := writeRegistryIPAddress(registryAddressKey, macAddr, registryMap); err != nil {
			errs = append(errs, fmt.Errorf("writing addresses to registry: %w", err))
		}
	}

	if err := errors.Join(errs...); err != nil {
		return err
	}

	galog.Infof("Successfully setup NIC: %q", nicConfig.Interface.Name())
	return nil
}

// currentState contains the current state of the NIC. The addresses that are
// present on the NIC and the addresses that are recorded in the registry.
type currentState struct {
	// presentAddrs contains the addresses that are present on the NIC, keyed by
	// their exact unmasked host IP string to match Windows unicast address keys.
	presentAddrs address.IPAddressMap
	// registryRecordedAddrs contains the addresses that are recorded in the
	// registry.
	registryRecordedAddrs address.IPAddressMap
}

// hostIPKey returns the exact unmasked host IP string for addr.
func hostIPKey(addr *address.IPAddr) string {
	if addr == nil {
		return ""
	}
	if addr.IP != nil {
		return addr.IP.String()
	}
	if addr.CIDR != nil && addr.CIDR.IP != nil {
		return addr.CIDR.IP.String()
	}
	return addr.String()
}

// parseInterfaceAddr extracts the exact unmasked host IP key and parsed IPAddr
// from a net.Addr reported by an interface.
func parseInterfaceAddr(addr net.Addr) (string, *address.IPAddr, bool) {
	switch a := addr.(type) {
	case *net.IPNet:
		if a != nil && len(a.IP) > 0 {
			ip := a.IP
			return ip.String(), &address.IPAddr{IP: &ip, CIDR: a}, true
		}
	case *net.IPAddr:
		if a != nil && len(a.IP) > 0 {
			ip := a.IP
			return ip.String(), &address.IPAddr{IP: &ip}, true
		}
	}
	ipAddr, err := address.ParseIP(addr.String())
	if err != nil {
		return "", nil, false
	}
	return hostIPKey(ipAddr), ipAddr, true
}

// hasPresentAddr returns true if the host IP of addr is currently bound on the
// NIC.
func (cs *currentState) hasPresentAddr(addr *address.IPAddr) bool {
	_, ok := cs.presentAddrs[hostIPKey(addr)]
	return ok
}

// newAddresses returns a map of addresses that are present in the addrs map but
// not in the presentAddrs map.
func (cs *currentState) newAddresses(addrs address.IPAddressMap) address.IPAddressMap {
	res := make(address.IPAddressMap)
	for k, v := range addrs {
		if !cs.hasPresentAddr(v) {
			res[k] = v
		}
	}
	return res
}

// unwantedAddresses returns a map of addresses that are present in the registry
// but not in the addrs map.
func (cs *currentState) unwantedAddresses(addrs address.IPAddressMap) address.IPAddressMap {
	res := make(address.IPAddressMap)
	for k, v := range cs.registryRecordedAddrs {
		if _, ok := addrs[k]; !ok {
			res[k] = v
		}
	}
	return res
}

// nicCurrentState returns the current state of the NIC, it contains the
// currently configured addresses of the NIC and the addresses that are recorded
// in the registry.
func nicCurrentState(iface *ethernet.Interface, macAddr string) (*currentState, error) {
	addrs, err := iface.Addrs()
	if err != nil {
		return nil, fmt.Errorf("failed to get addresses for interface %s: %w", iface.Name(), err)
	}

	presentAddrs := make(address.IPAddressMap, len(addrs))
	for _, addr := range addrs {
		hostIP, ipAddr, ok := parseInterfaceAddr(addr)
		if !ok {
			galog.Debugf("Invalid interface address: %q", addr.String())
			continue
		}
		presentAddrs[hostIP] = ipAddr
	}

	registryIPAddressMap, err := readRegistryIPAddress(registryAddressKey, macAddr)
	if err != nil {
		return nil, fmt.Errorf("failed to get addresses from registry: %w", err)
	}

	return &currentState{
		presentAddrs:          presentAddrs,
		registryRecordedAddrs: registryIPAddressMap,
	}, nil
}

// writeRegistryIPAddress writes the addresses to the registry. It also removes
// the legacy colon-less registry value if it exists.
func writeRegistryIPAddress(key string, macAddr string, registryMap address.IPAddressMap) error {
	// Write the new colon-separated value before deleting the legacy colon-less
	// value so a write failure or crash cannot leave both absent.
	if err := writeRegistryMulti(key, macAddr, registryMap.IPs()); err != nil {
		return err
	}

	legacyFormat := strings.ReplaceAll(macAddr, ":", "")
	if legacyFormat != macAddr {
		if err := deleteRegistryValue(key, legacyFormat); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return fmt.Errorf("deleting legacy registry value: %w", err)
		}
	}

	return nil
}

// readRegistryIPAddress returns a map of IP addresses that are recorded in the
// registry. The guest agent's old/deprecated format is supported for backward
// compatibility.
func readRegistryIPAddress(key string, mac string) (address.IPAddressMap, error) {
	var (
		data []string
		err  error
	)

	// The old agent stored MAC addresses without the ':', use the deprecated
	// format as a fallback.
	macAddresses := []string{mac, strings.Replace(mac, ":", "", -1)}
	for _, macAddress := range macAddresses {
		data, err = readRegistryMulti(key, macAddress)
		if err != nil {
			if errors.Is(err, registry.ErrNotExist) {
				galog.V(2).Debugf("Failed to read registry key %q, name %q: %v", key, macAddress, err)
				continue
			}
			return nil, fmt.Errorf("failed to get addresses from registry: %w", err)
		}
		galog.V(2).Debugf("Successfully read registry key %q, name %q", key, macAddress)
		break
	}

	return address.NewIPAddressMap(data, nil), nil
}
