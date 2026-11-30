// Author: Rabindra Neupane
package network

import (
	"fmt"
	"net"
)

// GetLocalIP determines the host's active outbound or LAN IPv4 address.
func GetLocalIP() (string, error) {
	if conn, err := net.Dial("udp", "8.8.8.8:80"); err == nil {
		defer conn.Close()
		return conn.LocalAddr().(*net.UDPAddr).IP.String(), nil
	} else {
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
	return "127.0.0.1", nil
}

// DiscoverDevices probes every host in the local /24 IPv4 subnet on port 8080 for FileSync peers.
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

	probeCh := make(chan Device, 254)
	for octet := 1; octet <= 254; octet++ {
		candidateIP := fmt.Sprintf("%d.%d.%d.%d", v4[0], v4[1], v4[2], octet)
		if candidateIP == hostIP {
			continue
		}
		go func(ip string) {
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
			probeCh <- Device{}
		}(candidateIP)
	}

	found := make([]Device, 0)
	for i := 0; i < 253; i++ {
		if peer := <-probeCh; peer.DeviceIP != "" {
			found = append(found, peer)
		}
	}
	return found
}
