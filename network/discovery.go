// Author: Rabindra Neupane
//
// Local IPv4 detection and concurrent /24 LAN subnet scanning on port 8080 to
// discover active FileSync coordinators and peers.

package network

import (
	"fmt"
	"net"
)

// GetLocalIP determines the host's outbound LAN IPv4 address via a UDP probe,
// falling back to non-loopback network interfaces or localhost if offline.
func GetLocalIP() (string, error) {
	if probeUdpConn, udpDialErr := net.Dial("udp", "8.8.8.8:80"); udpDialErr == nil {
		defer probeUdpConn.Close()
		return probeUdpConn.LocalAddr().(*net.UDPAddr).IP.String(), nil
	} else {
		ifaceAddrList, ifaceListErr := net.InterfaceAddrs()
		if ifaceListErr != nil {
			return "", udpDialErr
		}
		for _, ifaceAddrItem := range ifaceAddrList {
			if ipNetPtr, isIpNet := ifaceAddrItem.(*net.IPNet); isIpNet && !ipNetPtr.IP.IsLoopback() {
				if ipv4Addr := ipNetPtr.IP.To4(); ipv4Addr != nil {
					return ipv4Addr.String(), nil
				}
			}
		}
	}
	return "127.0.0.1", nil
}

// DiscoverDevices concurrently pings every host in the local /24 IPv4 subnet
// on port 8080 and returns all responsive FileSync peers.
func DiscoverDevices() []Device {
	hostIpStr, ipLookupErr := GetLocalIP()
	if ipLookupErr != nil {
		fmt.Println("Could not get local IP address:", ipLookupErr)
		return []Device{}
	}

	parsedHostIpv4 := net.ParseIP(hostIpStr).To4()
	if parsedHostIpv4 == nil {
		fmt.Println("Could not parse local IPv4 address:", hostIpStr)
		return []Device{}
	}

	// Probe all 253 peer host addresses concurrently on port 8080.
	probeResultChan := make(chan Device, 254)
	for hostOctetIdx := 1; hostOctetIdx <= 254; hostOctetIdx++ {
		targetPeerIp := fmt.Sprintf("%d.%d.%d.%d", parsedHostIpv4[0], parsedHostIpv4[1], parsedHostIpv4[2], hostOctetIdx)
		if targetPeerIp == hostIpStr {
			continue
		}

		go func(probedIpStr string) {
			pingReplyObj, pingCallErr := PingDevice(probedIpStr + ":8080")
			if pingCallErr == nil && pingReplyObj.Success {
				foundPeerObj := Device{
					Coordinator:   pingReplyObj.Coordinator,
					CAFingerprint: pingReplyObj.CAFingerprint,
					DeviceName:    pingReplyObj.DeviceName,
					DeviceIP:      probedIpStr,
					DevicePort:    8080,
					DeviceOnline:  true,
				}
				fmt.Println("FileSync device found:", foundPeerObj.DeviceName, foundPeerObj.DeviceIP)
				probeResultChan <- foundPeerObj
				return
			}
			probeResultChan <- Device{}
		}(targetPeerIp)
	}

	// Collect one channel result per launched subnet probe.
	discoveredList := make([]Device, 0)
	for replyIdx := 0; replyIdx < 253; replyIdx++ {
		if peerCandidate := <-probeResultChan; peerCandidate.DeviceIP != "" {
			discoveredList = append(discoveredList, peerCandidate)
		}
	}
	return discoveredList
}
