// Author: Rabindra Neupane
//
// Local network discovery helpers for FileSync.
// This file determines the machine's active IPv4 address and scans the local
// /24 subnet for other FileSync devices listening on the default port.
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
	if conn, err := net.Dial("udp", "8.8.8.8:80"); err == nil {
		defer conn.Close()
		return conn.LocalAddr().(*net.UDPAddr).IP.String(), nil
	} else {
		// Fall back to the first non-loopback IPv4 interface address.
		addrs, ifErr := net.InterfaceAddrs()
		if ifErr != nil {
			return "", err
		}
		for _, addr := range addrs {
			if ipNet, ok := addr.(*net.IPNet); ok && !ipNet.IP.IsLoopback() {
				if v4 := ipNet.IP.To4(); v4 != nil {
					return v4.String(), nil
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
	hostIP, err := GetLocalIP()
	if err != nil {
		fmt.Println("Could not get local IP address:", err)
		return []Device{}
	}

	v4 := net.ParseIP(hostIP).To4()
	if v4 == nil {
		fmt.Println("Could not parse local IPv4 address:", hostIP)
		return []Device{}
	}

	/*
		Probe all usable addresses in the local /24 subnet concurrently.
		The buffered channel is large enough to receive one result from each
		candidate without blocking the scanning goroutines.
	*/
	probeCh := make(chan Device, 254)
	for octet := 1; octet <= 254; octet++ {
		candidateIP := fmt.Sprintf("%d.%d.%d.%d", v4[0], v4[1], v4[2], octet)
		if candidateIP == hostIP {
			continue
		}

		go func(ip string) {
			// Ping the standard FileSync port and build a peer record when found.
			resp, pingErr := PingDevice(ip + ":8080")
			if pingErr == nil && resp.Success {
				peer := Device{
					Coordinator:   resp.Coordinator,
					CAFingerprint: resp.CAFingerprint,
					DeviceName:    resp.DeviceName,
					DeviceIP:      ip,
					DevicePort:    8080,
					DeviceOnline:  true,
				}
				fmt.Println("FileSync device found:", peer.DeviceName, peer.DeviceIP)
				probeCh <- peer
				return
			}

			// Send an empty result so the collector knows this probe completed.
			probeCh <- Device{}
		}(candidateIP)
	}

	// Collect one response for every address that was actually probed.
	found := make([]Device, 0)
	for i := 0; i < 253; i++ {
		if peer := <-probeCh; peer.DeviceIP != "" {
			found = append(found, peer)
		}
	}

	return found
}
