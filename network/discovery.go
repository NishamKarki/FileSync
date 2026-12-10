// Author: Rabindra Neupane

// LAN discovery probes possible coordinator addresses and gathers matching responses.
// A discovered address is presented to the client before pairing starts.

package network

import (
	"fmt"
	"net"
)

// This local-address detection helper was implemented by Rabindra Neupane.
//
// GetLocalIP determines the host's active outbound or LAN IPv4 address.
// It first checks the address used for an outbound UDP connection, then falls
// back to the system's network interfaces when that approach is unavailable.
func GetLocalIP() (string, error) {
	if localIPConn, operationDialError := net.Dial("udp", "8.8.8.8:80"); operationDialError == nil {
		defer localIPConn.Close()
		return localIPConn.LocalAddr().(*net.UDPAddr).IP.String(), nil
	} else {
		// Fall back to the first non-loopback IPv4 interface address.
		interfaceAddrsAddrs, interfaceAddrsError := net.InterfaceAddrs()
		if interfaceAddrsError != nil {
			return "", operationDialError
		}
		for _, rangeValueAddr := range interfaceAddrsAddrs {
			if discoveryIPNet, hasMatchingValue := rangeValueAddr.(*net.IPNet); hasMatchingValue && !discoveryIPNet.IP.IsLoopback() {
				if localIPV4 := discoveryIPNet.IP.To4(); localIPV4 != nil {
					return localIPV4.String(), nil
				}
			}
		}
	}

	// Use localhost when no usable LAN address can be identified.
	return "127.0.0.1", nil
}

// This LAN peer discovery routine was implemented by Rabindra Neupane.
//
// DiscoverDevices probes every host in the local /24 IPv4 subnet on port 8080
// and returns FileSync peers that respond successfully to the /ping endpoint.
func DiscoverDevices() []Device {
	discoveryHostIP, getLocalError := GetLocalIP()
	if getLocalError != nil {
		fmt.Println("Could not get local IP address:", getLocalError)
		return []Device{}
	}

	discoverDevicesV4 := net.ParseIP(discoveryHostIP).To4()
	if discoverDevicesV4 == nil {
		fmt.Println("Could not parse local IPv4 address:", discoveryHostIP)
		return []Device{}
	}

	/*
		Probe all usable addresses in the local /24 subnet concurrently.
		The buffered channel is large enough to receive one result from each
		candidate without blocking the scanning goroutines.
	*/
	discoveryProbeCh := make(chan Device, 254)
	for discoverDevicesOctet := 1; discoverDevicesOctet <= 254; discoverDevicesOctet++ {
		discoveryCandidateIP := fmt.Sprintf("%d.%d.%d.%d", discoverDevicesV4[0], discoverDevicesV4[1], discoverDevicesV4[2], discoverDevicesOctet)
		if discoveryCandidateIP == discoveryHostIP {
			continue
		}

		go func(discoverDevicesIP string) {
			// Ping the standard FileSync port and build a peer record when found.
			remoteHTTPResponse, pingDeviceError := PingDevice(discoverDevicesIP + ":8080")
			if pingDeviceError == nil && remoteHTTPResponse.Success {
				selectedRemotePeer := Device{
					Coordinator:   remoteHTTPResponse.Coordinator,
					CAFingerprint: remoteHTTPResponse.CAFingerprint,
					DeviceName:    remoteHTTPResponse.DeviceName,
					DeviceIP:      discoverDevicesIP,
					DevicePort:    8080,
					DeviceOnline:  true,
				}
				fmt.Println("FileSync device found:", selectedRemotePeer.DeviceName, selectedRemotePeer.DeviceIP)
				discoveryProbeCh <- selectedRemotePeer
				return
			}

			// Send an empty result so the collector knows this probe completed.
			discoveryProbeCh <- Device{}
		}(discoveryCandidateIP)
	}

	// Collect one response for every address that was actually probed.
	hasMatchingEntry := make([]Device, 0)
	for currentItemIndex := 0; currentItemIndex < 253; currentItemIndex++ {
		if probeChPeer := <-discoveryProbeCh; probeChPeer.DeviceIP != "" {
			hasMatchingEntry = append(hasMatchingEntry, probeChPeer)
		}
	}

	return hasMatchingEntry
}
