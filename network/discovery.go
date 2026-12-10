// Author: Rabindra Neupane
//
// Local discovery finds the machine's outbound IPv4 address and probes the surrounding /24 subnet
// for FileSync peers on port 8080.

package network

import (
	"fmt"
	"net"
)

// This local-address detection helper was implemented by Rabindra Neupane.
//
// GetLocalIP determines the host's active outbound or LAN IPv4 address. It first looks at the
// address used for an outbound UDP connection, then falls back to the system's network interfaces
// when that approach is unavailable.
func GetLocalIP() (string, error) {
	// Ask the operating system which local address its outbound route would use. The UDP dial
	// selects a route without sending a discovery payload.
	if outboundNetworkConnection, networkConnectionError := net.Dial("udp", "8.8.8.8:80"); networkConnectionError == nil {
		defer outboundNetworkConnection.Close()
		return outboundNetworkConnection.LocalAddr().(*net.UDPAddr).IP.String(), nil
	} else {
		// Fall back to the first non-loopback IPv4 interface address.
		interfaceNetworkAddresses, interfaceLookupError := net.InterfaceAddrs()
		if interfaceLookupError != nil {
			return "", networkConnectionError
		}
		for _, requestedNetworkAddress := range interfaceNetworkAddresses {
			if interfaceIPNetwork, wasOperationSuccessful := requestedNetworkAddress.(*net.IPNet); wasOperationSuccessful && !interfaceIPNetwork.IP.IsLoopback() {
				if localIPv4Address := interfaceIPNetwork.IP.To4(); localIPv4Address != nil {
					return localIPv4Address.String(), nil
				}
			}
		}
	}

	// Use localhost when no usable LAN address can be identified.
	return "127.0.0.1", nil
}

// This LAN peer discovery routine was implemented by Rabindra Neupane.
//
// DiscoverSyncPeerDevices probes every host in the local /24 IPv4 subnet on port 8080
// and returns FileSync peers that respond successfully to the /ping endpoint.
func DiscoverSyncPeerDevices() []Device {
	localOutboundIP, currentOperationError := GetLocalIP()
	if currentOperationError != nil {
		fmt.Println("Could not get local IP address:", currentOperationError)
		return []Device{}
	}

	// Use the IPv4 form so the subnet scan can reuse the first three address octets.
	localIPv4Address := net.ParseIP(localOutboundIP).To4()
	if localIPv4Address == nil {
		fmt.Println("Could not parse local IPv4 address:", localOutboundIP)
		return []Device{}
	}

	/*
		Probe all usable addresses in the local /24 subnet concurrently.
		The buffered channel is large enough to receive one result from each
		candidate without blocking the scanning goroutines.
	*/
	peerProbeResults := make(chan Device, 254)
	for hostAddressOctet := 1; hostAddressOctet <= 254; hostAddressOctet++ {
		candidatePeerIP := fmt.Sprintf("%d.%d.%d.%d", localIPv4Address[0], localIPv4Address[1], localIPv4Address[2], hostAddressOctet)
		if candidatePeerIP == localOutboundIP {
			continue
		}

		go func(currentPeerAddress string) {
			// Ping the standard FileSync port and build a peer record when found.
			receivedHTTPResponse, peerPingError := PingSyncPeerDevice(currentPeerAddress + ":8080")
			if peerPingError == nil && receivedHTTPResponse.PeerPingSucceeded {
				remotePeerDevice := Device{
					IsCoordinatorDevice:      receivedHTTPResponse.IsCoordinatorDevice,
					CoordinatorCAFingerprint: receivedHTTPResponse.CoordinatorCAFingerprint,
					PeerDeviceName:           receivedHTTPResponse.PeerDeviceName,
					PeerDeviceIP:             currentPeerAddress,
					PeerDevicePort:           8080,
					IsPeerOnline:             true,
				}
				fmt.Println("FileSync device found:", remotePeerDevice.PeerDeviceName, remotePeerDevice.PeerDeviceIP)
				peerProbeResults <- remotePeerDevice
				return
			}

			// Transmit an empty result so the collector knows this probe completed.
			peerProbeResults <- Device{}
		}(candidatePeerIP)
	}

	// Gather one response for every address that was actually probed.
	wasMatchingEntryFound := make([]Device, 0)
	for completedProbeCount := 0; completedProbeCount < 253; completedProbeCount++ {
		if remotePeerDevice := <-peerProbeResults; remotePeerDevice.PeerDeviceIP != "" {
			wasMatchingEntryFound = append(wasMatchingEntryFound, remotePeerDevice)
		}
	}

	return wasMatchingEntryFound
}
